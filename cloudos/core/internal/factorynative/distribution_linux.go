package factorynative

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
)

type distributionTarget struct {
	session *portableSession
	blank   *blankDistributionTarget
}

func withDistributionTarget[Result any](ctx context.Context, use func(distributionTarget) (Result, error)) (Result, error) {
	var empty Result
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return empty, errors.New("native distribution requires root")
	}
	registered, err := loadProfile()
	if err == nil {
		host := linuxHost{registered}
		return withNativeLock(ctx, registered, func() (Result, error) {
			return openPortableSession(ctx, host, true, func(session portableSession) (Result, error) {
				return use(distributionTarget{session: &session})
			})
		})
	}
	if !errors.Is(err, os.ErrNotExist) {
		return empty, err
	}
	policy, err := loadBlankDistributionPolicy()
	if err != nil {
		return empty, errors.Join(ErrDistributionUnavailable, err)
	}
	return withNativeLock(ctx, policy.target, func() (Result, error) {
		blank, err := identifyBlankDistribution(ctx, policy)
		if err != nil {
			return empty, err
		}
		return use(distributionTarget{blank: &blank})
	})
}

func (target distributionTarget) status() DistributionState {
	if target.blank != nil {
		return target.blank.status()
	}
	session := *target.session
	catalog := session.catalog
	state := DistributionState{SystemID: session.store.host.registered.systemID, Pending: catalog.Pending != nil || catalog.Persistent(), Draft: catalog.Draft != nil,
		Token: distributionHash([]any{"cloudos/native-catalog/v1", catalog.Binding, catalog.Revision, catalog.Published, catalog.Pending})}
	lineage := catalog.Lineage()
	state.V0Digest = hex.EncodeToString(lineage[:])
	state.V0Bytes = session.store.seal.Images[0].File.Size
	if child, ok := catalog.SlotVersion(baseline.V1); ok {
		state.V1Digest = hex.EncodeToString(child.Image.ContentDigest[:])
	}
	if catalog.Release != nil {
		release := catalog.ReleaseHistory()
		state.Release = &release
	}
	return state
}

func InspectDistribution(ctx context.Context) (DistributionState, error) {
	return withDistributionTarget(ctx, func(target distributionTarget) (DistributionState, error) {
		state := target.status()
		if target.blank != nil {
			state.FreeBytes = target.blank.freeBytes
			return state, nil
		}
		if state.Pending || target.session.store.state.cacheBusy || target.session.store.state.next != nil {
			state.Pending = true
			return state, nil
		}
		err := target.session.withPublished(ctx, false, func(mount versionMount) error {
			var err error
			state.FreeBytes, err = distributionFree(mount.point)
			return err
		}, func(request imagebundle.ExportRequest) error {
			state.V0Bytes = request.V0.Size
			if request.V1 != nil {
				state.V1Bytes = request.V1.Size
			}
			return nil
		})
		return state, err
	})
}

func ExportDistribution(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	if use == nil {
		return errors.New("missing distribution export callback")
	}
	_, err := withDistributionTarget(ctx, func(target distributionTarget) (bool, error) {
		if target.session == nil || target.session.catalog.Pending != nil {
			return false, ErrDistributionUnavailable
		}
		return true, target.session.withPublished(ctx, false, nil, func(request imagebundle.ExportRequest) error {
			if request.V1 == nil {
				request.DefaultSlot = imagebundle.SlotV0
			} else {
				request.DefaultSlot = imagebundle.SlotV1
				if request.Release == nil {
					return errors.New("legacy V1 needs explicit release registration before LAN distribution")
				}
			}
			manifest, err := describeDistribution(request)
			if err != nil {
				return err
			}
			return use(manifest, request)
		})
	})
	return err
}

func describeDistribution(request imagebundle.ExportRequest) (imagebundle.Manifest, error) {
	manifest := imagebundle.Manifest{Version: 1, SystemID: request.SystemID, DefaultSlot: request.DefaultSlot, Release: request.Release}
	first := int64(imagebundle.Alignment)
	if request.Release != nil {
		first, manifest.Version = distributionReleaseOffset, imagebundle.Version
	}
	member := func(source imagebundle.Source, slot imagebundle.Slot, offset int64) (imagebundle.Member, error) {
		info, err := readEnvelope(source.Reader, source.Size)
		if err != nil {
			return imagebundle.Member{}, err
		}
		return imagebundle.Member{Slot: slot, Offset: offset, Size: source.Size, SHA256: source.SHA256,
			VirtualSize: int64(info.VirtualDiskSize), VirtualDiskID: info.VirtualDiskID.String(),
			FileWriteGUID: info.FileWriteGUID.String(), DataWriteGUID: info.DataWriteGUID.String()}, nil
	}
	var err error
	manifest.V0, err = member(request.V0, imagebundle.SlotV0, first)
	if err != nil {
		return imagebundle.Manifest{}, err
	}
	if request.V1 != nil {
		offset := (first + manifest.V0.Size + imagebundle.Alignment - 1) &^ (imagebundle.Alignment - 1)
		child, err := member(*request.V1, imagebundle.SlotV1, offset)
		if err != nil {
			return imagebundle.Manifest{}, err
		}
		child.ParentDataGUID = manifest.V0.DataWriteGUID
		manifest.V1 = &child
	}
	return manifest, validateDistributionManifest(manifest)
}

func PreviewDistribution(ctx context.Context, manifest imagebundle.Manifest) (DistributionPreview, error) {
	if err := validateDistributionManifest(manifest); err != nil {
		return DistributionPreview{}, err
	}
	return withDistributionTarget(ctx, func(target distributionTarget) (DistributionPreview, error) {
		preview := previewDistribution(target.status(), manifest)
		if !preview.CanInstall || preview.Action == "synced" {
			return preview, nil
		}
		space := func(point string) error {
			err := withDistributionScratch(point, manifest, false, func(root *os.Root, _ string) error {
				var err error
				preview.FreeBytes, err = stageSpace(versionMount{point: point}, root, manifest, preview.State.Empty)
				return err
			})
			if errors.Is(err, errNoDistributionScratch) {
				preview.FreeBytes, err = stageSpace(versionMount{point: point}, nil, manifest, preview.State.Empty)
			}
			return err
		}
		var err error
		if target.blank != nil {
			err = target.blank.mount(ctx, false, space)
		} else {
			session := target.session
			err = session.store.mount(ctx, false, true, func(mount versionMount) error {
				if err := preventDistributionPersonalConflict(mount.point); err != nil {
					return err
				}
				return space(mount.point)
			})
		}
		if err != nil {
			preview.CanInstall, preview.Reason = false, err.Error()
		}
		return preview, nil
	})
}

func checkDistributionConsent(preview DistributionPreview, token string) error {
	if !preview.CanInstall || token != preview.Token || !validSealGeneration(token) {
		return fmt.Errorf("native receive approval does not match the current target and manifest (%s)", preview.Action)
	}
	return nil
}

func RegisterDistributionRelease(ctx context.Context, system string, source *imagerelease.History) error {
	_, err := withPortableCatalog(ctx, system, func(session portableSession) (bool, error) {
		if session.catalog.Persistent() {
			return false, errors.New("请先处理不还原模式下的系统盘更改")
		}
		if session.catalog.Draft != nil {
			return false, errors.New("resolve the existing draft before registering a reference release")
		}
		base, ok := session.catalog.SlotVersion(baseline.V0)
		child, hasChild := session.catalog.SlotVersion(baseline.V1)
		if !ok || !hasChild {
			return false, errors.New("reference registration requires a published V1")
		}
		if err := session.withPublished(ctx, false, nil, func(request imagebundle.ExportRequest) error {
			if request.V1 == nil {
				return baseline.ErrInvalid
			}
			return errors.Join(verifyDigest(ctx, request.V0.Reader, request.V0.Size, base.Image.ContentDigest),
				verifyDigest(ctx, request.V1.Reader, request.V1.Size, child.Image.ContentDigest))
		}); err != nil {
			return false, err
		}
		if err := session.store.host.recheck(ctx, session.store.state); err != nil {
			return false, err
		}
		return true, session.engine.RegisterRelease(system, session.catalog.Lineage(), child.Image.ContentDigest, source)
	})
	return err
}

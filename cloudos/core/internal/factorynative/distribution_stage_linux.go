package factorynative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/vhdx"
	"clouddesktop/shared/vhdhandoff"
)

func checkDistributionDirectory(dir *os.Root, fresh bool) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	pinned := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	if err := noAlternateType(pinned, ".", true); err != nil {
		return err
	}
	if fresh {
		return protectDistributionObject(pinned, distributionDirectoryDescriptor(dir.Name()))
	}
	name := filepath.Base(dir.Name())
	if name == filepath.Dir(cachelayout.Control) || name == filepath.Base(cachelayout.Control) {
		return nil
	}
	descriptor, err := versionDescriptor(pinned)
	if err == nil && name == filepath.Base(cachelayout.Systems) && !bytes.Equal(descriptor, instanceDirectoryDescriptor()) {
		return errors.New("unexpected WINCACHE Systems directory ACL")
	}
	return err
}

func withDistributionScratch(point string, manifest imagebundle.Manifest, create bool, use func(*os.Root, string) error) error {
	return distributionScratch(point, manifest, create, checkDistributionDirectory, use)
}

func stageSpace(mount versionMount, root *os.Root, manifest imagebundle.Manifest, empty bool) (uint64, error) {
	available, err := distributionFree(mount.point)
	if err != nil {
		return 0, err
	}
	var bytes uint64
	for _, candidate := range []struct {
		member *imagebundle.Member
		name   string
	}{{manifest.V1, imagebundle.V1Filename}, {&manifest.V0, imagebundle.V0Filename}} {
		if candidate.member == nil || candidate.member.Slot == imagebundle.SlotV0 && !empty {
			continue
		}
		need := uint64(candidate.member.Size)
		if root == nil {
			bytes += need
			continue
		}
		info, err := root.Lstat(candidate.name)
		if err == nil {
			proof, ok := info.Sys().(*syscall.Stat_t)
			if !ok || !info.Mode().IsRegular() || proof.Nlink != 1 || info.Size() < 0 || info.Size() > candidate.member.Size || proof.Blocks < 0 || uint64(proof.Blocks) > ^uint64(0)/512 {
				return 0, errors.New("invalid existing receive candidate")
			}
			need -= min(need, uint64(proof.Blocks)*512)
		} else if !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		bytes += need
	}
	return available, mount.checkSpace(uint64(manifest.V0.VirtualSize) + bytes + 16*mib)
}

func distributionFree(point string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(point, &stat); err != nil || stat.Bsize <= 0 || stat.Bavail > stat.Blocks || stat.Bavail > ^uint64(0)/uint64(stat.Bsize) {
		return 0, fmt.Errorf("cannot establish available WINCACHE space: %v", err)
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func preventDistributionPersonalConflict(point string) error {
	root, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer root.Close()
	cloud, err := distributionChild(root, filepath.Dir(cachelayout.Control), false, checkDistributionDirectory)
	if err != nil {
		return err
	}
	defer cloud.Close()
	control, err := distributionChild(cloud, filepath.Base(cachelayout.Control), false, checkDistributionDirectory)
	if errors.Is(err, errNoDistributionScratch) {
		return nil
	}
	if err != nil {
		return err
	}
	defer control.Close()
	if _, err := control.Lstat(vhdhandoff.PendingName); !errors.Is(err, os.ErrNotExist) {
		return errors.New("personal disk boot handoff is pending or unreadable")
	}
	return nil
}

func StageDistribution(ctx context.Context, manifest imagebundle.Manifest, token string, use DistributionUse) error {
	if use == nil {
		return errors.New("missing native receive callback")
	}
	if err := validateDistributionManifest(manifest); err != nil {
		return err
	}
	_, err := withDistributionTarget(ctx, func(target distributionTarget) (bool, error) {
		state := target.status()
		preview := previewDistribution(state, manifest)
		if err := checkDistributionConsent(preview, token); err != nil {
			return false, err
		}
		if preview.Action == "synced" {
			return false, errors.New("target is already synchronized; request the Install receipt without staging")
		}
		stage := func(point string, sources *imagebundle.ExportRequest) error {
			return withDistributionScratch(point, manifest, true, func(root *os.Root, path string) error {
				free, err := stageSpace(versionMount{point: point}, root, manifest, state.Empty)
				if err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return use(DistributionScratch{Root: root, Path: path, FreeBytes: free, State: state, Sources: sources})
			})
		}
		if target.blank != nil {
			return true, target.blank.mount(ctx, true, func(point string) error { return stage(point, nil) })
		}
		session := target.session
		if err := session.store.host.inspectESP(ctx, session.store.state); err != nil {
			return false, err
		}
		req, err := portableImportRequest(manifest)
		if err != nil {
			return false, err
		}
		if _, err := session.engine.PlanImport(req); err != nil {
			return false, err
		}
		var point string
		return true, session.withPublished(ctx, true, func(mount versionMount) error {
			point = mount.point
			return preventDistributionPersonalConflict(point)
		}, func(sources imagebundle.ExportRequest) error {
			if err := checkDistributionLocalBase(sources.V0, manifest, state.V0Digest); err != nil {
				return err
			}
			return stage(point, &sources)
		})
	})
	return err
}

func checkDistributionLocalBase(source imagebundle.Source, manifest imagebundle.Manifest, lineage string) error {
	member := manifest.V0
	exact := source.Size == member.Size && source.SHA256 == member.SHA256
	if lineage != manifest.BaseIdentity() || !exact && manifest.Release == nil {
		return errors.New("approved V0 does not match the immutable local file")
	}
	vhd, err := readEnvelope(source.Reader, source.Size)
	if err != nil {
		return err
	}
	if vhd.HasParent || vhd.HasPendingLog() || vhd.VirtualDiskSize != uint64(member.VirtualSize) || vhd.VirtualDiskID.String() != member.VirtualDiskID ||
		exact && vhd.FileWriteGUID.String() != member.FileWriteGUID || vhd.DataWriteGUID.String() != member.DataWriteGUID {
		return errors.New("approved V0 metadata does not match the immutable local file")
	}
	return nil
}

func matchDistributionMember(file *os.File, info os.FileInfo, member imagebundle.Member) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || stat.Ino < 16 || stat.Ino >= 1<<48 || info.Size() != member.Size {
		return errors.New("receive candidate is not a single-link file of the expected size")
	}
	vhd, err := readEnvelope(file, info.Size())
	if err != nil {
		return err
	}
	parent := ""
	if vhd.HasParent && vhd.Parent != nil {
		if id, err := vhdx.ParseGUID(vhd.Parent.Entries[vhdx.ParentKeyLinkage]); err == nil && !id.IsZero() {
			parent = id.String()
		} else {
			return errors.New("receive candidate has an invalid parent linkage")
		}
	}
	if vhd.HasPendingLog() || vhd.HasParent != (member.Slot == imagebundle.SlotV1) || vhd.VirtualDiskSize != uint64(member.VirtualSize) ||
		vhd.VirtualDiskID.String() != member.VirtualDiskID || vhd.FileWriteGUID.String() != member.FileWriteGUID ||
		vhd.DataWriteGUID.String() != member.DataWriteGUID || parent != member.ParentDataGUID {
		return errors.New("receive candidate VHDX metadata does not match the approved manifest")
	}
	return nil
}

func moveDistributionCandidate(ctx context.Context, mount versionMount, manifest imagebundle.Manifest, member imagebundle.Member, name string, moved *os.FileInfo) error {
	return withDistributionScratch(mount.point, manifest, false, func(scratch *os.Root, path string) error {
		filename := imagebundle.V0Filename
		if member.Slot == imagebundle.SlotV1 {
			filename = imagebundle.V1Filename
		}
		if err := noAlternateType(path, filename, false); err != nil {
			return err
		}
		file, info, err := openRegular(scratch, filename, imagebundle.MaxMemberSize)
		if err != nil {
			return err
		}
		if err := errors.Join(matchDistributionMember(file, info, member), file.Sync(), file.Close()); err != nil {
			return err
		}
		boot := mount.boot
		if err := errors.Join(ctx.Err(), absentVersionFile(boot, name), requireSnapshot(scratch, filename, info)); err != nil {
			return err
		}
		if err := renameDistributionFile(scratch, filename, boot, name); err != nil {
			return err
		}
		if moved != nil {
			*moved = info
		}
		return errors.Join(requireSnapshot(boot, name, info), syncFactoryDir(scratch), syncFactoryDir(boot))
	})
}

func renameDistributionFile(from *os.Root, source string, to *os.Root, target string) error {
	if !safeVersionFilename(source) || !safeVersionFilename(target) {
		return errors.New("invalid receive candidate name")
	}
	src, err := from.Open(".")
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := to.Open(".")
	if err != nil {
		return err
	}
	defer dst.Close()
	return syscall.Renameat(int(src.Fd()), source, int(dst.Fd()), target)
}

func restoreDistributionCandidate(ctx context.Context, mount versionMount, manifest imagebundle.Manifest, plan baseline.Plan, moved os.FileInfo) error {
	if moved == nil {
		return nil
	}
	return withDistributionScratch(mount.point, manifest, false, func(scratch *os.Root, _ string) error {
		name := plan.Version.ImageName()
		current, err := mount.boot.Lstat(name)
		if err != nil || !sameDistributionCandidateAcrossMounts(moved, current) {
			return errors.Join(errors.New("cannot restore the exact promoted receive candidate"), err)
		}
		if err := errors.Join(ctx.Err(), absentVersionFile(scratch, imagebundle.V1Filename)); err != nil {
			return err
		}
		if err := renameDistributionFile(mount.boot, name, scratch, imagebundle.V1Filename); err != nil {
			return err
		}
		return errors.Join(requireSnapshot(scratch, imagebundle.V1Filename, current), syncFactoryDir(mount.boot), syncFactoryDir(scratch))
	})
}

func sameDistributionCandidateAcrossMounts(before, after os.FileInfo) bool {
	if before == nil || after == nil || !before.Mode().IsRegular() || !after.Mode().IsRegular() || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return false
	}
	left, leftOK := before.Sys().(*syscall.Stat_t)
	right, rightOK := after.Sys().(*syscall.Stat_t)
	return leftOK && rightOK && left.Nlink == 1 && right.Nlink == 1 && left.Ino == right.Ino
}

func InstallDistribution(ctx context.Context, manifest imagebundle.Manifest, token string) (DistributionReceipt, error) {
	if err := validateDistributionManifest(manifest); err != nil {
		return DistributionReceipt{}, err
	}
	return withDistributionTarget(ctx, func(target distributionTarget) (DistributionReceipt, error) {
		var empty DistributionReceipt
		preview := previewDistribution(target.status(), manifest)
		if err := checkDistributionConsent(preview, token); err != nil {
			return empty, err
		}
		if target.blank != nil {
			return target.blank.install(ctx, manifest)
		}
		session := target.session
		if err := session.store.host.inspectESP(ctx, session.store.state); err != nil {
			return empty, err
		}
		if preview.Action != "synced" {
			req, err := portableImportRequest(manifest)
			if err != nil || manifest.V1 == nil {
				return empty, errors.Join(baseline.ErrInvalid, err)
			}
			if err := session.withPublished(ctx, false, nil, func(sources imagebundle.ExportRequest) error {
				return checkDistributionLocalBase(sources.V0, manifest, preview.State.V0Digest)
			}); err != nil {
				return empty, err
			}
			var moved os.FileInfo
			if err := session.installCandidate(ctx, manifest, req, nil, func(mount versionMount, name string) error {
				if err := preventDistributionPersonalConflict(mount.point); err != nil {
					return err
				}
				return moveDistributionCandidate(ctx, mount, manifest, *manifest.V1, name, &moved)
			}, func(clean context.Context, mount versionMount, plan baseline.Plan) error {
				return restoreDistributionCandidate(clean, mount, manifest, plan, moved)
			}); err != nil {
				return empty, err
			}
		}
		return session.distributionReceipt(ctx, manifest)
	})
}

func (session portableSession) distributionReceipt(ctx context.Context, manifest imagebundle.Manifest) (DistributionReceipt, error) {
	var receipt DistributionReceipt
	catalog, err := session.engine.Load()
	if err != nil || catalog.Pending != nil || catalog.Draft != nil || catalog.Persistent() {
		return receipt, errors.Join(errors.New("cannot confirm installed catalog"), err)
	}
	session.catalog = catalog
	state := (distributionTarget{session: &session}).status()
	if previewDistribution(state, manifest).Action != "synced" {
		return receipt, errors.New("installed catalog does not name the approved release")
	}
	if err := session.withPublished(ctx, false, nil, func(request imagebundle.ExportRequest) error {
		if err := checkDistributionLocalBase(request.V0, manifest, state.V0Digest); err != nil {
			return err
		}
		if manifest.V1 != nil && (request.V1 == nil || request.V1.Size != manifest.V1.Size) {
			return errors.New("installed sealed VHDX has an unexpected length")
		}
		request.DefaultSlot = manifest.DefaultSlot
		actual, err := describeDistribution(request)
		if err == nil && request.V0.SHA256 != manifest.V0.SHA256 {
			actual.V0 = manifest.V0
			if actual.V1 != nil && manifest.V1 != nil {
				actual.V1.Offset = manifest.V1.Offset
			}
		}
		if err != nil || distributionManifestHash(actual) != distributionManifestHash(manifest) {
			return errors.Join(errors.New("installed sealed VHDX metadata differs from approved manifest"), err)
		}
		return nil
	}); err != nil {
		return receipt, err
	}
	receipt = DistributionReceipt{SystemID: state.SystemID, ManifestHash: distributionManifestHash(manifest), V0Digest: state.V0Digest, V1Digest: state.V1Digest, Bootable: true}
	if state.Release != nil {
		head, _ := state.Release.Latest()
		receipt.ReleaseID, receipt.Revision = head.ID, head.Revision
	}
	return receipt, nil
}

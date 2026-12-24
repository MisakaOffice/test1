package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type versionReclaimCandidate struct {
	name, id string
}

func (store versionStorage) reclaim(ctx context.Context, engine *baseline.Engine, catalog baseline.Catalog, fullNTFS bool) (baseline.Catalog, error) {
	if catalog.Pending != nil || catalog.IsLegacy() {
		return catalog, baseline.ErrPending
	}
	ordinary, published, discarded, versions := catalog.ReclaimableOrdinary(), catalog.ReclaimablePublishedDrafts(), catalog.ReclaimableDiscardedDrafts(), catalog.ReclaimableVersions()
	if len(ordinary)+len(published)+len(discarded)+len(versions) == 0 {
		return catalog, nil
	}
	if err := store.verifyVersionLayout(ctx, catalog, fullNTFS); err != nil {
		return catalog, err
	}
	finish := func(check []versionReclaimCandidate, confirm func(uint64) error) error {
		if err := store.removeReclaimedVersions(ctx, check, catalog.PreviousBase); err != nil {
			return err
		}
		if err := store.host.recheck(ctx, store.state); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := confirm(catalog.Revision); err != nil {
			return err
		}
		current, err := engine.Load()
		if err == nil {
			catalog = current
		}
		return err
	}
	var reclaimErr error
	for _, child := range ordinary {
		if err := finish([]versionReclaimCandidate{{child.Name(), child.FileID}}, func(revision uint64) error {
			return engine.ConfirmOrdinaryReclaimed(revision, child)
		}); err != nil {
			reclaimErr = errors.Join(reclaimErr, err)
		}
	}
	for _, child := range published {
		if err := finish([]versionReclaimCandidate{{child.Name(), child.Draft.FileID}}, func(revision uint64) error {
			return engine.ConfirmPublishedDraftReclaimed(revision, child)
		}); err != nil {
			reclaimErr = errors.Join(reclaimErr, err)
		}
	}
	for _, child := range discarded {
		if err := finish([]versionReclaimCandidate{{child.Name(), child.Draft.FileID}}, func(revision uint64) error {
			return engine.ConfirmDiscardedDraftReclaimed(revision, child)
		}); err != nil {
			reclaimErr = errors.Join(reclaimErr, err)
		}
	}
	for _, version := range catalog.ReclaimableVersions() {
		if err := finish([]versionReclaimCandidate{{version.ID.TemplateName(), version.Template.FileID}, {version.ID.ImageName(), version.Image.FileID}},
			func(revision uint64) error { return engine.ConfirmVersionReclaimed(revision, version) }); err != nil {
			reclaimErr = errors.Join(reclaimErr, err)
		}
	}
	return catalog, reclaimErr
}

func (store versionStorage) removeReclaimedVersions(ctx context.Context, want []versionReclaimCandidate, previous *baseline.RetiredBase) error {
	check := newVersionPreflight()
	failures := map[string]error{}
	for _, candidate := range want {
		if err := store.observe(ctx, check, candidate.name, candidate.id); err != nil {
			failures[candidate.name] = err
		}
	}
	return store.mount(ctx, len(check.refs) != 0, false, func(mount versionMount) (resultErr error) {
		var targets []versionObject
		parents := make(map[string]*vhdx.Info, len(want))
		for _, candidate := range want {
			if _, found := check.refs[candidate.name]; !found {
				if err := absentVersionFile(mount.boot, candidate.name); err != nil {
					return errors.Join(failures[candidate.name], err)
				}
				parents[candidate.name] = nil
				continue
			}
			object, err := check.open(mount, candidate.name)
			if err != nil {
				return err
			}
			defer func() { resultErr = errors.Join(resultErr, object.file.Close()) }()
			info, err := readEnvelope(object.file, object.info.Size())
			if err != nil || (info.HasPendingLog() && (!info.HasParent || !strings.HasPrefix(candidate.name, "retired-"))) {
				return fmt.Errorf("cannot verify reclaim candidate %s: %v", candidate.name, err)
			}
			parents[candidate.name] = info
			if !info.HasParent && candidate.name != baseName && ((previous != nil && candidate.id == previous.Image.FileID && candidate.name == (baseline.RetiredOrdinary{TxID: previous.TxID}).Name()) || strings.HasPrefix(candidate.name, "retired-")) {
				if live := liveBaseIdentity(mount); live != nil && live.DataWriteGUID == info.DataWriteGUID && live.VirtualDiskID == info.VirtualDiskID {
					parents[candidate.name] = nil
				}
			}
			targets = append(targets, object)
		}
		if err := mount.verifyNoVersionChildren(ctx, parents); err != nil {
			return err
		}
		for _, object := range targets {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := object.stable(mount); err != nil {
				return err
			}
			if err := mount.boot.Remove(object.name); err != nil {
				return err
			}
			if err := syncFactoryDir(mount.boot); err != nil {
				return err
			}
			if err := absentVersionFile(mount.boot, object.name); err != nil {
				return err
			}
		}
		return nil
	})
}

func (mount versionMount) verifyNoVersionChildren(ctx context.Context, candidates map[string]*vhdx.Info) error {
	dir, err := mount.boot.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	for checked := 0; checked < 4096; {
		names, err := dir.Readdirnames(128)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			lower := strings.ToLower(name)
			if _, candidate := candidates[name]; candidate || !strings.HasSuffix(lower, ".vhdx") && !strings.HasSuffix(lower, ".vhdx.new") {
				continue
			}
			if err := mount.checkVersionChild(name, candidates); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil || len(names) == 0 {
			return fmt.Errorf("cannot enumerate P4 Boot directory for dependent VHDX files: %v", err)
		}
		checked += len(names)
	}
	return errors.New("too many entries to establish P4 Boot dependencies")
}

func liveBaseIdentity(mount versionMount) *vhdx.Info {
	file, stat, err := openRegular(mount.boot, baseName, maxVirtualSize+maxVirtualSize/64)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := readEnvelope(file, stat.Size())
	if err != nil || info.HasParent {
		return nil
	}
	return info
}

func (mount versionMount) checkVersionChild(name string, candidates map[string]*vhdx.Info) error {
	if err := noAlternateType(mount.point+factoryCachePath, name, false); err != nil {
		return err
	}
	file, stat, err := openRegular(mount.boot, name, maxVirtualSize+maxVirtualSize/64)
	if err != nil {
		return err
	}
	object := versionObject{name, file, stat}
	info, err := readEnvelope(file, stat.Size())
	if err = errors.Join(err, object.stable(mount), file.Close()); err != nil || (info.HasPendingLog() && (!info.HasParent || info.Parent == nil)) {
		return fmt.Errorf("cannot rule out an offline dependency from %s: %v", name, err)
	}
	if info.HasParent {
		if _, err := info.Parent.Linkage(); err != nil {
			return fmt.Errorf("cannot verify the parent linkage of %s: %w", name, err)
		}
	}
	for parentName, parent := range candidates {
		if versionRefersTo(info, parentName, parent) {
			return fmt.Errorf("retaining %s: %s still references it", parentName, name)
		}
	}
	return nil
}

func confirmVersionRetention(engine *baseline.Engine, catalog baseline.Catalog, result *VersionResult, reclaimErr error) (baseline.Catalog, error) {
	if reclaimErr != nil {
		result.MaintenanceWarning = "还原点操作已提交，部分旧文件未回收；请在 CloudOS 运行 baseline-reclaim 检查。"
	}
	current, err := engine.Load()
	if err != nil || current.Pending != nil || current.Published != catalog.Published || current.Latest != catalog.Latest {
		return baseline.Catalog{}, errors.Join(errors.New("cannot confirm committed catalog after retention maintenance"), reclaimErr, err)
	}
	return current, nil
}

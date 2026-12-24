package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const maxOrphanCandidates = 256

// storageSummaryBudget bounds the best-effort storage probe inside
// baseline-status so a slow cache mount never consumes the caller's whole
// status timeout.
const storageSummaryBudget = 6 * time.Second

type orphanScan struct {
	candidates []orphanCandidate
	skipped    []string
	refs       map[string]ntfsReference
}

func (mount versionMount) listOrphanCandidates(ctx context.Context) (candidates []orphanCandidate, skipped []string, resultErr error) {
	dir, err := mount.boot.Open(".")
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	var names []string
	for checked := 0; checked < 4096; {
		batch, err := dir.Readdirnames(128)
		for _, name := range batch {
			if orphanCandidateName(name) {
				names = append(names, name)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(batch) == 0 {
			return nil, nil, fmt.Errorf("cannot enumerate P4 Boot directory for orphaned VHDX files: %v", err)
		}
		checked += len(batch)
		if checked >= 4096 {
			return nil, nil, errors.New("too many entries to establish P4 Boot orphans")
		}
	}
	if len(names) > maxOrphanCandidates {
		return nil, nil, fmt.Errorf("%d orphan candidates exceed the supported limit", len(names))
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		object, err := mount.open(name)
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		info, err := readEnvelope(object.file, object.info.Size())
		err = errors.Join(orphanDeletable(info, err), object.stable(mount), object.file.Close())
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		candidates = append(candidates, orphanCandidate{name, uint64(object.info.Size()), info})
	}
	return candidates, skipped, nil
}

func (store versionStorage) scanOrphans(ctx context.Context, catalog baseline.Catalog, inspect func(versionMount) error) (orphanScan, error) {
	var listed []orphanCandidate
	var skipped []string
	err := store.mount(ctx, false, false, func(mount versionMount) error {
		var err error
		listed, skipped, err = mount.listOrphanCandidates(ctx)
		if err != nil {
			return err
		}
		if inspect != nil {
			return inspect(mount)
		}
		return nil
	})
	if err != nil {
		return orphanScan{}, err
	}
	referenced := referencedVersionIdentities(catalog)
	named := map[string]bool{}
	for _, name := range catalogVersionNames(catalog) {
		named[name] = true
	}
	scan := orphanScan{refs: map[string]ntfsReference{}}
	byName := map[string]orphanCandidate{}
	var names []string
	for _, candidate := range listed {
		byName[candidate.name] = candidate
		if named[candidate.name] {
			continue
		}
		names = append(names, candidate.name)
	}
	orphans, unresolved := filterOrphanNames(names, func(name string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		ref, err := readVersionReference(ctx, store.state.disk.parts[3], name)
		if err != nil {
			return "", err
		}
		scan.refs[name] = ref
		return versionFileID(ref), nil
	}, referenced)
	if err := ctx.Err(); err != nil {
		return orphanScan{}, err
	}
	for _, name := range orphans {
		scan.candidates = append(scan.candidates, byName[name])
	}
	scan.skipped = append(skipped, unresolved...)
	return scan, nil
}

func catalogVersionNames(catalog baseline.Catalog) []string {
	names := []string{baseName, blankName, activeName}
	for _, versions := range [][]baseline.Version{catalog.Versions, catalog.Detached} {
		for _, version := range versions {
			names = append(names, version.ID.ImageName(), version.ID.TemplateName())
		}
	}
	if catalog.Draft != nil {
		names = append(names, catalog.Draft.Name())
	}
	if catalog.Reclaim != nil {
		names = append(names, catalog.Reclaim.Name())
	}
	for _, ordinary := range catalog.OldOrdinary {
		names = append(names, ordinary.Name())
	}
	for _, retired := range catalog.RetiredDrafts {
		names = append(names, retired.Name())
	}
	if catalog.Pending != nil {
		names = append(names, catalog.Pending.StageName(), catalog.Pending.RetiredName())
	}
	if catalog.LegacyBackup != nil {
		names = append(names, catalogVersionNames(catalog.LegacyBackup.Catalog)...)
	}
	return names
}

func (store versionStorage) reclaimOrphans(ctx context.Context, catalog baseline.Catalog, result *VersionResult) error {
	if catalog.Pending != nil || catalog.IsLegacy() {
		return baseline.ErrPending
	}
	if catalog.Draft != nil {
		return errors.New("an image draft is registered; publish or discard it before reclaiming orphaned files")
	}
	scan, err := store.scanOrphans(ctx, catalog, nil)
	if err != nil {
		return err
	}
	result.SkippedFiles = scan.skipped
	if len(scan.candidates) == 0 {
		return nil
	}
	check := versionPreflight{scan.refs, map[string]os.FileInfo{}}
	err = store.mount(ctx, true, false, func(mount versionMount) (resultErr error) {
		var targets []versionObject
		parents := make(map[string]*vhdx.Info, len(scan.candidates))
		for _, candidate := range scan.candidates {
			object, err := check.open(mount, candidate.name)
			if err != nil {
				return err
			}
			defer func() { resultErr = errors.Join(resultErr, object.file.Close()) }()
			info, err := readEnvelope(object.file, object.info.Size())
			if err := orphanDeletable(info, err); err != nil {
				return fmt.Errorf("cannot verify orphan candidate %s: %w", candidate.name, err)
			}
			if info.DataWriteGUID != candidate.info.DataWriteGUID || uint64(object.info.Size()) != candidate.size {
				return fmt.Errorf("%s changed between isolated mounts", candidate.name)
			}
			parents[candidate.name] = info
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
			result.ReclaimedFiles = append(result.ReclaimedFiles, object.name)
			result.ReclaimedBytes += uint64(object.info.Size())
		}
		return nil
	})
	if err != nil {
		return err
	}
	return store.host.recheck(ctx, store.state)
}

func (store versionStorage) storageSummary(ctx context.Context, catalog baseline.Catalog) (*StorageSummary, error) {
	if catalog.Pending != nil || catalog.IsLegacy() {
		return nil, errors.New("catalog is pending or legacy")
	}
	ctx, cancel := context.WithTimeout(ctx, storageSummaryBudget)
	defer cancel()
	var summary StorageSummary
	sizeOf := func(mount versionMount, name string) uint64 {
		if !safeVersionFilename(name) {
			return 0
		}
		info, err := mount.boot.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return 0
		}
		return uint64(info.Size())
	}
	scan, err := store.scanOrphans(ctx, catalog, func(mount versionMount) error {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(mount.point, &stat); err != nil || stat.Bsize <= 0 || stat.Bavail > stat.Blocks {
			return fmt.Errorf("cannot establish WINCACHE space: %v", err)
		}
		summary.CacheTotalBytes = stat.Blocks * uint64(stat.Bsize)
		summary.CacheFreeBytes = stat.Bavail * uint64(stat.Bsize)
		summary.BaseBytes = sizeOf(mount, baseName) + sizeOf(mount, blankName)
		summary.BaseDynamic, summary.BaseVirtualBytes, summary.BaseCompactEstimateBytes = describeBaseFormat(ctx, mount)
		summary.ActiveBytes = sizeOf(mount, activeName)
		for _, version := range catalog.Versions {
			if version.ID != 0 {
				summary.PublishedBytes += sizeOf(mount, version.ID.ImageName()) + sizeOf(mount, version.ID.TemplateName())
			}
		}
		for _, name := range reclaimableCatalogNames(catalog) {
			summary.ReclaimableBytes += sizeOf(mount, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, candidate := range scan.candidates {
		summary.OrphanBytes += candidate.size
	}
	return &summary, nil
}

// describeBaseFormat reports whether base.vhdx is already dynamic, its
// virtual size, and the best-effort compaction estimate for a fixed base.
// Any failure degrades to "fixed, unknown" without a compaction estimate so
// the desktop never offers a compaction it cannot quantify.
func describeBaseFormat(ctx context.Context, mount versionMount) (dynamic bool, virtual, estimate uint64) {
	if !safeVersionFilename(baseName) {
		return false, 0, 0
	}
	file, err := mount.boot.Open(baseName)
	if err != nil {
		return false, 0, 0
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return false, 0, 0
	}
	info, err := readEnvelope(file, stat.Size())
	if err != nil || info.HasParent {
		return false, 0, 0
	}
	virtual = info.VirtualDiskSize
	if info.IsDynamicBase() {
		return true, virtual, 0
	}
	if ctx.Err() != nil {
		return false, virtual, 0
	}
	return false, virtual, estimateCompactBase(ctx, file, info)
}

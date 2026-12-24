package factorynative

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/bootpolicy"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type compactStage struct {
	oldSize, newSize int64
	digest           [32]byte
}

func compactBasePreflight(catalog baseline.Catalog) error {
	switch {
	case catalog.IsLegacy():
		return baseline.ErrMigrationRequired
	case catalog.Pending != nil:
		return baseline.ErrPending
	case catalog.Persistent():
		return errors.New("请先处理不还原模式下的系统盘更改")
	case catalog.Draft != nil:
		return errors.New("an image draft is registered; publish or discard it before compacting base.vhdx")
	case catalog.Reclaim != nil:
		return errors.New("a retired working layer is pending reclaim; run baseline-reclaim before compacting base.vhdx")
	case catalog.PreviousBase != nil:
		return errors.New("the previous base.vhdx is still retained; reclaim it or roll the compaction back first")
	case len(catalog.Versions) == 0:
		return baseline.ErrInvalid
	case catalog.Active == nil:
		return errors.New("no active Windows working layer; start Windows once before compacting base.vhdx")
	}
	return nil
}

// compactBase replaces the fixed base.vhdx with a sparse dynamic copy that
// drops all-zero and NTFS-free 2 MiB blocks, keeping every child linkage.
func (store versionStorage) compactBase(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog) (uint64, error) {
	if err := compactBasePreflight(catalog); err != nil {
		return 0, err
	}
	old := catalog.Versions[0].Image
	if err := store.verifyVersionLayout(ctx, catalog, true); err != nil {
		return 0, err
	}
	temp, err := randomCompactStageName()
	if err != nil {
		return 0, err
	}
	check := newVersionPreflight()
	if err := store.observe(ctx, check, baseName, old.FileID); err != nil {
		return 0, err
	}
	var staged compactStage
	err = store.mount(ctx, true, true, func(mount versionMount) error {
		var err error
		staged, err = store.stageCompactBase(ctx, mount, check, catalog, temp)
		return err
	})
	if err != nil {
		return 0, err
	}
	if err := store.confirmReferences(ctx, check); err != nil {
		return 0, err
	}
	if err := store.host.recheck(ctx, store.state); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	plan, err := engine.PlanCompactBase(old.ContentDigest, staged.digest)
	if err != nil {
		return 0, err
	}
	tx, err := engine.PrepareCompactBase(old.ContentDigest, staged.digest)
	if err != nil {
		return 0, err
	}
	if tx.Plan != plan {
		return 0, errors.New("durable intent differs from verified plan")
	}
	err = store.mount(ctx, true, false, func(mount versionMount) error {
		object, err := check.open(mount, temp)
		if err != nil {
			return err
		}
		if err := errors.Join(moveVersionFile(mount.boot, temp, tx.StageName(), object.info), object.file.Close()); err != nil {
			return err
		}
		base, err := check.open(mount, baseName)
		if err != nil {
			return err
		}
		if err := errors.Join(moveVersionFile(mount.boot, baseName, tx.RetiredName(), base.info), base.file.Close()); err != nil {
			return err
		}
		stage, err := mount.open(tx.StageName())
		if err != nil {
			return err
		}
		return errors.Join(moveVersionFile(mount.boot, tx.StageName(), baseName, stage.info), stage.file.Close())
	})
	if err != nil {
		return 0, errors.Join(baseline.ErrPending, err)
	}
	if err := store.finishCompactBase(ctx, root, engine, catalog, tx, tx.RetiredName()); err != nil {
		return 0, errors.Join(baseline.ErrPending, err)
	}
	if staged.newSize >= staged.oldSize {
		return 0, nil
	}
	return uint64(staged.oldSize - staged.newSize), nil
}

func (store versionStorage) stageCompactBase(ctx context.Context, mount versionMount, check versionPreflight, catalog baseline.Catalog, temp string) (_ compactStage, resultErr error) {
	base, err := check.open(mount, baseName)
	if err != nil {
		return compactStage{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, base.stable(mount), base.file.Close()) }()
	info, err := readEnvelope(base.file, base.info.Size())
	if err != nil {
		return compactStage{}, err
	}
	if info.HasParent || info.HasPendingLog() {
		return compactStage{}, errors.New("base.vhdx is not a clean parentless VHDX")
	}
	if !info.LeaveBlocksAllocated {
		return compactStage{}, errors.New("base.vhdx is already a dynamic (sparse) VHDX; nothing to compact")
	}
	image, err := loadDiskImage(base.file, info, nil, false)
	if err != nil {
		return compactStage{}, err
	}
	proof, err := ntfsFreeProof(ctx, image)
	if err != nil {
		return compactStage{}, fmt.Errorf("NTFS free-space proof for base.vhdx: %w", err)
	}
	candidates, err := compactCandidateBlocks(image, proof)
	if err != nil {
		return compactStage{}, err
	}
	opts := compactCreateOptions(info)
	required, err := vhdx.DynamicSize(opts, candidates.count())
	if err != nil {
		return compactStage{}, err
	}
	if err := mount.checkCompactSpace(required); err != nil {
		return compactStage{}, err
	}
	if err := absentVersionFile(mount.boot, temp); err != nil {
		return compactStage{}, err
	}
	err = stageVersionComposition(ctx, mount.boot, temp, func(file *os.File) error {
		return vhdx.WriteDynamic(ctx, file, opts, candidates.each, func(index uint64, data []byte) (bool, error) {
			offset := index * image.block
			if err := readAt(image, data, offset); err != nil {
				return false, err
			}
			return compactBlockKept(data, offset, proof), nil
		})
	})
	if err != nil {
		return compactStage{}, fmt.Errorf("write compacted base.vhdx: %w", err)
	}
	stage, err := mount.open(temp)
	if err != nil {
		return compactStage{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, stage.file.Close()) }()
	if uint64(stage.info.Size()) > required {
		return compactStage{}, errors.New("compacted base.vhdx exceeded its reserved size")
	}
	stageInfo, err := readEnvelope(stage.file, stage.info.Size())
	if err != nil {
		return compactStage{}, err
	}
	if err := checkCompactIdentity(info, stageInfo); err != nil {
		return compactStage{}, err
	}
	next, err := loadDiskImage(stage.file, stageInfo, nil, false)
	if err != nil {
		return compactStage{}, err
	}
	if err := compareCompactBase(ctx, image, next, proof); err != nil {
		return compactStage{}, err
	}
	for _, name := range compactBaseChildren(catalog) {
		if err := mount.checkCompactChild(name, stageInfo); err != nil {
			return compactStage{}, err
		}
	}
	digest, err := versionFileDigest(ctx, stage)
	if err != nil {
		return compactStage{}, err
	}
	if digest == catalog.Versions[0].Image.ContentDigest {
		return compactStage{}, errors.New("compacted base.vhdx is byte-identical to the fixed base.vhdx")
	}
	if err := stage.stable(mount); err != nil {
		return compactStage{}, err
	}
	if err := copyCompactProtection(mount.point, baseName, temp); err != nil {
		return compactStage{}, err
	}
	protected, err := mount.open(temp)
	if err != nil {
		return compactStage{}, err
	}
	if err := protected.file.Close(); err != nil {
		return compactStage{}, err
	}
	if protected.info.Size() != stage.info.Size() || !os.SameFile(protected.info, stage.info) {
		return compactStage{}, errors.New("compacted base.vhdx changed while applying Windows protection")
	}
	check.seen[temp] = protected.info
	return compactStage{oldSize: base.info.Size(), newSize: stage.info.Size(), digest: digest}, nil
}

func (mount versionMount) checkCompactChild(name string, base *vhdx.Info) error {
	present, err := presentVersionFile(mount.boot, name)
	if err != nil || !present {
		return err
	}
	child, err := mount.open(name)
	if err != nil {
		return err
	}
	info, err := readEnvelope(child.file, child.info.Size())
	if err = errors.Join(err, child.file.Close()); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := checkLineage(base, info); err != nil {
		return fmt.Errorf("%s would not resolve to the compacted base.vhdx: %w", name, err)
	}
	return nil
}

func (mount versionMount) checkCompactSpace(required uint64) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(mount.point, &stat); err != nil || stat.Bsize <= 0 || stat.Bavail > stat.Blocks {
		return fmt.Errorf("cannot establish available WINCACHE space: %v", err)
	}
	available := stat.Bavail * uint64(stat.Bsize)
	need := required + compactSpaceReserve
	if available < need {
		return fmt.Errorf("insufficient WINCACHE space to stage the compacted base.vhdx: need %d bytes free, have %d (short by %d); reclaim or remove files first: %w", need, available, need-available, syscall.ENOSPC)
	}
	return nil
}

func randomCompactStageName() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return "stage-" + hex.EncodeToString(random[:]) + ".vhdx", nil
}

// copyCompactProtection applies the Windows read-only descriptor of source to
// target so the compacted copy inherits the exact factory protection. It
// leaves target untouched (preserving its NTFS change time) when the
// descriptor already matches.
func copyCompactProtection(point, source, target string) error {
	boot := point + factoryCachePath
	canonical, err := versionDescriptor(boot + "/" + source)
	if err != nil {
		return err
	}
	current := make([]byte, maxSecurityDescriptor)
	if count, err := syscall.Getxattr(boot+"/"+target, "system.ntfs_acl", current); err == nil && count > 0 && count <= len(current) && bytes.Equal(current[:count], canonical) {
		return nil
	}
	if err := syscall.Setxattr(boot+"/"+target, "system.ntfs_acl", canonical, 0); err != nil {
		return err
	}
	file, err := os.OpenFile(boot+"/"+target, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	readback, err := versionDescriptor(boot + "/" + target)
	if err != nil || !bytes.Equal(readback, canonical) {
		return fmt.Errorf("%s Windows protection did not read back verbatim: %v", target, err)
	}
	return nil
}

// ntfsFreeProof reads the NTFS $Bitmap of the Windows volume inside image and
// returns a proof usable to decide whether a byte range is entirely free.
func ntfsFreeProof(ctx context.Context, image *diskImage) (*ntfsDiscardProof, error) {
	part, _, err := windowsVolume(image)
	if err != nil {
		return nil, err
	}
	start, size := part.first*image.sector, part.count*image.sector
	var boot [512]byte
	if err = readAt(image, boot[:], start); err != nil {
		return nil, err
	}
	sector := uint64(le.Uint16(boot[11:]))
	per := uint64(boot[13])
	sectors := le.Uint64(boot[40:])
	if sector != image.sector || per == 0 || per > 128 || per&(per-1) != 0 || sectors == 0 || sectors > part.count {
		return nil, errors.New("unsupported NTFS geometry for free-space proof")
	}
	clusters := sectors / per
	count := (clusters + 7) / 8
	if count == 0 || count > 32*mib {
		return nil, errors.New("invalid NTFS allocation bitmap length")
	}
	var bitmap []byte
	err = withReadOnlyNBD(ctx, io.NewSectionReader(image, int64(start), int64(size)), image.sector, func(device string) error {
		var err error
		bitmap, err = runTool(ctx, "/usr/bin/ntfscat", int(count)+8, "--inode", "6", device)
		return err
	})
	if err != nil {
		return nil, err
	}
	if uint64(len(bitmap)) < count || uint64(len(bitmap)) > (count+7)&^uint64(7) {
		return nil, errors.New("incomplete NTFS allocation bitmap")
	}
	return &ntfsDiscardProof{start: start, size: clusters * per * sector, cluster: per * sector, bitmap: bitmap}, nil
}

// estimateCompactBase reports how many bytes compaction would save for a
// fixed base, or 0 when the estimate cannot be established.
func estimateCompactBase(ctx context.Context, file io.ReaderAt, info *vhdx.Info) uint64 {
	if info == nil || info.HasParent || !info.LeaveBlocksAllocated || info.HasPendingLog() {
		return 0
	}
	image, err := loadDiskImage(file, info, nil, false)
	if err != nil {
		return 0
	}
	proof, err := ntfsFreeProof(ctx, image)
	if err != nil {
		return 0
	}
	candidates, err := compactCandidateBlocks(image, proof)
	if err != nil {
		return 0
	}
	return compactEstimate(info, candidates.count())
}

// readCacheSerial reads the WINCACHE NTFS serial directly from the partition
// so recovery can mount P4 while the factory seal is absent or stale.
func readCacheSerial(cache blockPartition) (uint64, error) {
	if err := requireIdleCache(cache); err != nil {
		return 0, err
	}
	file, err := openBlock(cache.path, cache.dev, syscall.O_EXCL)
	if err != nil {
		return 0, err
	}
	var boot [512]byte
	if err := errors.Join(readAt(file, boot[:], 0), file.Close()); err != nil {
		return 0, err
	}
	serial := le.Uint64(boot[72:])
	if string(boot[3:11]) != "NTFS    " || le.Uint16(boot[510:]) != 0xaa55 || serial == 0 {
		return 0, errors.New("cannot identify exact WINCACHE NTFS volume")
	}
	return serial, nil
}

// replaceProfile atomically rewrites the factory profile with registered.
func replaceProfile(registered profile) error {
	data, err := encodeDistributionProfile(registered)
	if err = errors.Join(err, validateDistributionProfile(registered)); err != nil {
		return err
	}
	dir, err := openTrustedDir(filepath.Dir(profilePath))
	if err != nil {
		return err
	}
	defer dir.Close()
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	temp := "." + filepath.Base(profilePath) + "." + hex.EncodeToString(random[:])
	fd, err := syscall.Openat(int(dir.Fd()), temp, syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_CREAT|syscall.O_EXCL, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), temp)
	if err := errors.Join(file.Chmod(0600), writeAll(file, data), file.Sync(), file.Close()); err != nil {
		_ = syscall.Unlinkat(int(dir.Fd()), temp)
		return err
	}
	if err := syscall.Renameat(int(dir.Fd()), temp, int(dir.Fd()), filepath.Base(profilePath)); err != nil {
		_ = syscall.Unlinkat(int(dir.Fd()), temp)
		return err
	}
	if err := dir.Sync(); err != nil {
		return err
	}
	actual, err := loadProfile()
	if err != nil || actual != registered {
		return errors.Join(errors.New("cannot read back the rewritten factory profile"), err)
	}
	return nil
}

// adoptBase makes the registration, seal and catalog binding describe a
// base.vhdx with the given digest: it rewrites the profile when needed,
// re-seals when the seal is missing or no longer matches, and rebinds the
// catalog to the resulting seal generation. It returns the storage view that
// matches the adopted registration.
func (store versionStorage) adoptBase(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog, digest [32]byte) (versionStorage, error) {
	registered := store.host.registered
	registered.base = digest
	if current, err := loadProfile(); err != nil || current != registered {
		if err := replaceProfile(registered); err != nil {
			return versionStorage{}, fmt.Errorf("rewrite factory profile: %w", err)
		}
	}
	host := linuxHost{registered: registered}
	seal, generation, err := readSeal(root)
	if err == nil {
		err = seal.checkDeployment(registered, store.state.disk)
	}
	if err != nil {
		generation, err = host.buildSeal(ctx, root, store.state, &catalog)
		if err != nil {
			return versionStorage{}, fmt.Errorf("re-seal WINCACHE for the adopted base.vhdx: %w", err)
		}
		var actual string
		seal, actual, err = readSeal(root)
		if err != nil || actual != generation {
			return versionStorage{}, errors.Join(errors.New("cannot read back the new seal"), err)
		}
		if err := seal.checkDeployment(registered, store.state.disk); err != nil {
			return versionStorage{}, err
		}
	}
	binding := baseline.Binding{Installation: seal.Machine + ":" + seal.Disk, SealGeneration: generation}
	if binding != catalog.Binding {
		if err := engine.Rebind(binding); err != nil {
			return versionStorage{}, fmt.Errorf("rebind baseline catalog to the new seal: %w", err)
		}
	}
	return versionStorage{host: host, state: store.state, seal: seal}, nil
}

// baseEvidence derives the catalog artifact of the sealed base.vhdx exactly
// as catalog initialization does.
func (store versionStorage) baseEvidence(ctx context.Context) (baseline.Artifact, error) {
	check := newVersionPreflight()
	for _, name := range []string{baseName, blankName} {
		if err := store.observe(ctx, check, name, ""); err != nil {
			return baseline.Artifact{}, err
		}
	}
	var artifact baseline.Artifact
	err := store.mount(ctx, false, false, func(mount versionMount) (resultErr error) {
		base, err := check.open(mount, baseName)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, base.stable(mount), base.file.Close()) }()
		blank, err := check.open(mount, blankName)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, blank.stable(mount), blank.file.Close()) }()
		_, _, fingerprints, err := readVersionChain(ctx, []versionSource{base.source(baseName)}, nil, blank.source(blankName))
		if err != nil {
			return err
		}
		proof, err := mountedVersionArtifact(mount, base, fingerprints[0], store.seal.Images[0].SHA256, false)
		if err != nil {
			return err
		}
		ref := check.refs[baseName]
		actual := proof.proof
		actual.Sequence = ref.Sequence
		if err := store.seal.Images[0].matchFile(actual); err != nil {
			return fmt.Errorf("%s: %w", baseName, err)
		}
		artifact = proof.bind(ref)
		return nil
	})
	if err != nil {
		return baseline.Artifact{}, err
	}
	return artifact, store.confirmReferences(ctx, check)
}

// finishCompactBase completes a compaction whose files are already in place:
// profile, seal, binding, evidence and commit.
func (store versionStorage) finishCompactBase(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog, tx baseline.Transaction, retiredName string) error {
	old := catalog.Versions[0].Image
	adopted, err := store.adoptBase(ctx, root, engine, catalog, tx.Plan.ImageDigest)
	if err != nil {
		return err
	}
	check := newVersionPreflight()
	if err := adopted.observe(ctx, check, retiredName, old.FileID); err != nil {
		return fmt.Errorf("retired base.vhdx is not the registered original: %w", err)
	}
	artifact, err := adopted.baseEvidence(ctx)
	if err != nil {
		return err
	}
	if artifact.ContentDigest != tx.Plan.ImageDigest || artifact.FileID == old.FileID {
		return errors.New("new base.vhdx evidence does not match the pending compaction")
	}
	if err := adopted.host.recheck(ctx, adopted.state); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return adopted.commitBase(root, engine, tx, baseline.Evidence{Image: artifact, RetiredFileID: old.FileID})
}

func (store versionStorage) commitBase(root *os.Root, engine *baseline.Engine, tx baseline.Transaction, evidence baseline.Evidence) error {
	if err := store.rebindBasePolicies(root, tx.Plan.BaseDigest, tx.Plan.ImageDigest); err != nil {
		return err
	}
	return engine.Commit(tx, evidence)
}

func (store versionStorage) rebindBasePolicies(root *os.Root, before, after [32]byte) error {
	registered := store.host.registered
	binding := func(base [32]byte) string {
		return bootpolicy.Binding(registered.systemID, registered.machine.String(), registered.disk.String(), registered.esp.String(), registered.cache.String(), hex.EncodeToString(base[:]), hex.EncodeToString(registered.blank[:]))
	}
	return bootpolicy.Rebind(root, binding(before), binding(after))
}

// finishCompactBaseRollback completes a rollback whose fixed base.vhdx is back
// in place: profile, seal, binding, evidence and commit.
func (store versionStorage) finishCompactBaseRollback(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog, tx baseline.Transaction) error {
	previous := catalog.PreviousBase
	if previous == nil {
		return baseline.ErrPending
	}
	adopted, err := store.adoptBase(ctx, root, engine, catalog, tx.Plan.ImageDigest)
	if err != nil {
		return err
	}
	artifact, err := adopted.baseEvidence(ctx)
	if err != nil {
		return err
	}
	if artifact.FileID != previous.Image.FileID || artifact.ContentDigest != previous.Image.ContentDigest {
		return errors.New("restored base.vhdx is not the retained original")
	}
	if err := adopted.host.recheck(ctx, adopted.state); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return adopted.commitBase(root, engine, tx, baseline.Evidence{Image: artifact, RetiredFileID: catalog.Versions[0].Image.FileID})
}

// compactBaseRollback restores the retained fixed base.vhdx after a
// compaction and discards the compacted copy.
func (store versionStorage) compactBaseRollback(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog) error {
	if catalog.IsLegacy() || catalog.Pending != nil {
		return baseline.ErrPending
	}
	previous := catalog.PreviousBase
	if previous == nil {
		return errors.New("no retained previous base.vhdx to roll back to")
	}
	if catalog.Active == nil {
		return errors.New("no active Windows working layer; start Windows once before rolling back base.vhdx")
	}
	plan, err := engine.PlanCompactBaseRollback()
	if err != nil {
		return err
	}
	current := catalog.Versions[0].Image
	retiredName := baseline.RetiredOrdinary{TxID: previous.TxID}.Name()
	if err := store.verifyVersionLayout(ctx, catalog, false); err != nil {
		return err
	}
	check := newVersionPreflight()
	if err := store.observe(ctx, check, baseName, current.FileID); err != nil {
		return err
	}
	if err := store.observe(ctx, check, retiredName, previous.Image.FileID); err != nil {
		return err
	}
	err = store.mount(ctx, false, false, func(mount versionMount) (resultErr error) {
		base, err := check.open(mount, baseName)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, base.stable(mount), base.file.Close()) }()
		retired, err := check.open(mount, retiredName)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, retired.stable(mount), retired.file.Close()) }()
		baseInfo, err := readEnvelope(base.file, base.info.Size())
		if err != nil {
			return err
		}
		retiredInfo, err := readEnvelope(retired.file, retired.info.Size())
		if err != nil {
			return err
		}
		if retiredInfo.HasParent || !retiredInfo.LeaveBlocksAllocated || retiredInfo.HasPendingLog() {
			return fmt.Errorf("%s is not the fixed original base.vhdx", retiredName)
		}
		if err := checkCompactIdentity(retiredInfo, baseInfo); err != nil {
			return err
		}
		if _, err := versionDescriptor(mount.point + factoryCachePath + "/" + retiredName); err != nil {
			return fmt.Errorf("%s: %w", retiredName, err)
		}
		return verifyDigest(ctx, retired.file, retired.info.Size(), previous.Image.ContentDigest)
	})
	if err != nil {
		return err
	}
	if err := store.confirmReferences(ctx, check); err != nil {
		return err
	}
	if err := store.host.recheck(ctx, store.state); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := engine.PrepareCompactBaseRollback()
	if err != nil {
		return err
	}
	if tx.Plan != plan {
		return errors.New("durable intent differs from verified plan")
	}
	err = store.mount(ctx, true, false, func(mount versionMount) error {
		base, err := check.open(mount, baseName)
		if err != nil {
			return err
		}
		if err := errors.Join(moveVersionFile(mount.boot, baseName, tx.StageName(), base.info), base.file.Close()); err != nil {
			return err
		}
		retired, err := check.open(mount, retiredName)
		if err != nil {
			return err
		}
		if err := errors.Join(moveVersionFile(mount.boot, retiredName, baseName, retired.info), retired.file.Close()); err != nil {
			return err
		}
		return mount.removeCompactStage(ctx, tx.StageName())
	})
	if err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if err := store.finishCompactBaseRollback(ctx, root, engine, catalog, tx); err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	return nil
}

func (mount versionMount) removeCompactStage(ctx context.Context, name string) error {
	present, err := presentVersionFile(mount.boot, name)
	if err != nil || !present {
		return err
	}
	object, err := mount.open(name)
	if err != nil {
		return err
	}
	if err := errors.Join(ctx.Err(), object.stable(mount), object.file.Close()); err != nil {
		return err
	}
	if err := mount.boot.Remove(name); err != nil {
		return err
	}
	if err := syncFactoryDir(mount.boot); err != nil {
		return err
	}
	return absentVersionFile(mount.boot, name)
}

// recoverCompactBase finishes or undoes an interrupted compaction or
// compaction rollback from the files actually present in P4.
func (store versionStorage) recoverCompactBase(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog) error {
	tx := *catalog.Pending
	retiredName := tx.RetiredName()
	if tx.Plan.Action == baseline.RollbackCompactBase {
		if catalog.PreviousBase == nil {
			return baseline.ErrPending
		}
		retiredName = baseline.RetiredOrdinary{TxID: catalog.PreviousBase.TxID}.Name()
	}
	present := map[string]bool{}
	var plan compactRecoveryPlan
	err := store.mountChecked(ctx, false, false, readCacheSerial, func(mount versionMount) error {
		for _, name := range []string{baseName, tx.StageName(), retiredName} {
			found, err := presentVersionFile(mount.boot, name)
			if err != nil {
				return err
			}
			present[name] = found
		}
		var err error
		plan, err = planCompactRecovery(tx, retiredName, present, func(name string) ([32]byte, error) {
			object, err := mount.open(name)
			if err != nil {
				return [32]byte{}, err
			}
			digest, err := versionFileDigest(ctx, object)
			return digest, errors.Join(err, object.stable(mount), object.file.Close())
		})
		return err
	})
	if err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if plan.renameFrom != "" || plan.removeStage || plan.resume && tx.Plan.Action == baseline.CompactBase {
		err := store.mountChecked(ctx, true, false, readCacheSerial, func(mount versionMount) error {
			if plan.renameFrom != "" {
				object, err := mount.open(plan.renameFrom)
				if err != nil {
					return err
				}
				if err := errors.Join(moveVersionFile(mount.boot, plan.renameFrom, baseName, object.info), object.file.Close()); err != nil {
					return err
				}
			}
			if plan.removeStage {
				if err := mount.removeCompactStage(ctx, tx.StageName()); err != nil {
					return err
				}
			}
			if plan.resume && tx.Plan.Action == baseline.CompactBase {
				return copyCompactProtection(mount.point, retiredName, baseName)
			}
			return nil
		})
		if err != nil {
			return errors.Join(baseline.ErrPending, err)
		}
	}
	if plan.resume {
		if tx.Plan.Action == baseline.CompactBase {
			err = store.finishCompactBase(ctx, root, engine, catalog, tx, retiredName)
		} else {
			err = store.finishCompactBaseRollback(ctx, root, engine, catalog, tx)
		}
		if err != nil {
			return errors.Join(baseline.ErrPending, err)
		}
		return nil
	}
	adopted, err := store.adoptBase(ctx, root, engine, catalog, tx.Plan.BaseDigest)
	if err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if err := adopted.verifyVersionLayout(ctx, catalog, false); err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if err := adopted.host.recheck(ctx, adopted.state); err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if tx.Plan.Action == baseline.CompactBase {
		return engine.AbortCompactBase(tx)
	}
	return engine.Abort(tx, func(saved baseline.Catalog, pending baseline.Transaction) error {
		if saved.Revision != catalog.Revision || pending != tx {
			return baseline.ErrStale
		}
		return nil
	})
}

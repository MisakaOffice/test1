package factorynative

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/guestool/internal/baseline"
	"clouddesktop/guestool/internal/vhdx"
)

type versionStorage struct {
	host  linuxHost
	state identity
	seal  sealRecord
}

type versionMount struct {
	point string
	boot  *os.Root
}

type versionObject struct {
	name string
	file *os.File
	info os.FileInfo
}

type mountedArtifact struct {
	proof sealedFile
	meta  [32]byte
	full  [32]byte
}

func (store versionStorage) mount(ctx context.Context, write, full bool, use func(versionMount) error) error {
	if err := store.host.recheck(ctx, store.state); err != nil {
		return err
	}
	budget := uint64(quickLogBytes)
	if full {
		budget = logMaxBytes
	}
	flags, err := store.host.checkOuter(ctx, store.state, budget)
	if err != nil {
		return err
	}
	cache := store.state.disk.parts[3]
	serial, _, err := readCacheIdentity(ctx, cache)
	if err != nil || serial != store.seal.CacheSerial {
		return fmt.Errorf("WINCACHE volume serial does not match the factory seal: %v", err)
	}
	err = withCacheMount(ctx, cache, write, func(point string) (result error) {
		root, err := os.OpenRoot(point)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, root.Close()) }()
		if err := noAlternateType(point, ".", true); err != nil {
			return err
		}
		if err := noAlternateType(point, "CloudOS", true); err != nil {
			return err
		}
		cloud, err := factoryDir(root, "CloudOS")
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, cloud.Close()) }()
		if err := noAlternateType(point+"/CloudOS", "Boot", true); err != nil {
			return err
		}
		boot, err := factoryDir(cloud, "Boot")
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, boot.Close()) }()
		if err := restoreIdle(boot); err != nil {
			return err
		}
		return use(versionMount{point, boot})
	})
	if err != nil {
		return err
	}
	after, err := store.host.checkOuter(ctx, store.state, budget)
	if err != nil || after != flags {
		return fmt.Errorf("WINCACHE offline verdict changed after clean unmount: %v", err)
	}
	return nil
}

func (mount versionMount) open(name string) (versionObject, error) {
	if !safeVersionFilename(name) {
		return versionObject{}, errors.New("invalid VHDX file name")
	}
	if err := noAlternateType(mount.point+"/CloudOS/Boot", name, false); err != nil {
		return versionObject{}, err
	}
	file, info, err := openRegular(mount.boot, name, maxVirtualSize+maxVirtualSize/64)
	if err != nil {
		return versionObject{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || stat.Ino < 16 || stat.Ino >= 1<<48 {
		return versionObject{}, errors.Join(fmt.Errorf("%s is not a single-link NTFS object", name), file.Close())
	}
	return versionObject{name, file, info}, nil
}

func safeVersionFilename(name string) bool {
	if name == "" || len(name) > 64 || !strings.HasSuffix(name, ".vhdx") {
		return false
	}
	for _, char := range strings.TrimSuffix(name, ".vhdx") {
		if char != '-' && (char < '0' || char > '9') && (char < 'a' || char > 'z') {
			return false
		}
	}
	return true
}

func (object versionObject) source(label string) versionSource {
	return versionSource{label, chainSource{object.file, object.info.Size()}}
}

func (object versionObject) stable(mount versionMount) error {
	info, err := mount.boot.Lstat(object.name)
	if err != nil || !sameNTFSSnapshot(object.info, info) || !os.SameFile(object.info, info) {
		return fmt.Errorf("%s changed during offline verification: %v", object.name, err)
	}
	return nil
}

func (store versionStorage) reference(ctx context.Context, name string, number uint64) (ntfsReference, error) {
	ref, err := readVersionReference(ctx, store.state.disk.parts[3], name)
	if err != nil || ref.Number != number || ref.Sequence == 0 {
		return ntfsReference{}, fmt.Errorf("cannot confirm offline NTFS identity for %s: %v", name, err)
	}
	return ref, nil
}

func versionFileID(ref ntfsReference) string {
	return fmt.Sprintf("%012x:%04x", ref.Number, ref.Sequence)
}

func (proof mountedArtifact) bind(ref ntfsReference) baseline.Artifact {
	proof.proof.Sequence = ref.Sequence
	encoded, _ := json.Marshal(proof.proof)
	return baseline.Artifact{FileID: versionFileID(ref), QuickDigest: sumBytes(append(encoded, proof.meta[:]...)), ContentDigest: proof.full}
}

func versionFileDigest(ctx context.Context, object versionObject) ([32]byte, error) {
	var result [32]byte
	digest := sha256.New()
	size := object.info.Size()
	count, err := io.CopyBuffer(digest, contextualReader{ctx, io.NewSectionReader(object.file, 0, size)}, make([]byte, 4*mib))
	if err != nil || count != size {
		return result, fmt.Errorf("complete read of %s (%d of %d bytes): %v", object.name, count, size, err)
	}
	copy(result[:], digest.Sum(nil))
	return result, ctx.Err()
}

func absentVersionFile(root *os.Root, name string) error {
	if !safeVersionFilename(name) {
		return errors.New("invalid output VHDX name")
	}
	if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("VHDX target %s already exists or cannot be checked: %v", name, err)
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	for checked := 0; checked <= 4096; {
		names, err := dir.Readdirnames(128)
		for _, entry := range names {
			if strings.EqualFold(name, entry) {
				return fmt.Errorf("VHDX target %s aliases existing name %s", name, entry)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil || len(names) == 0 {
			return fmt.Errorf("cannot verify available VHDX name %s: %v", name, err)
		}
		checked += len(names)
	}
	return errors.New("too many files in the WINCACHE boot directory; offline retention maintenance required")
}

func moveVersionFile(root *os.Root, old, next string, before os.FileInfo) error {
	if !safeVersionFilename(old) || old == next {
		return errors.New("invalid VHDX rename source")
	}
	if err := absentVersionFile(root, next); err != nil {
		return err
	}
	if err := requireSnapshot(root, old, before); err != nil {
		return err
	}
	if err := root.Rename(old, next); err != nil {
		return err
	}
	if err := requireSnapshot(root, next, before); err != nil {
		return err
	}
	return syncFactoryDir(root)
}

func (mount versionMount) create(name string, parent versionObject, reserve bool) error {
	if err := absentVersionFile(mount.boot, name); err != nil {
		return err
	}
	info, err := readEnvelope(parent.file, parent.info.Size())
	if err != nil || info.HasPendingLog() {
		return fmt.Errorf("cannot read final parent identity: %v", err)
	}
	if reserve {
		if err := mount.checkSpace(info.VirtualDiskSize); err != nil {
			return err
		}
	}
	return vhdx.Create(filepath.Join(mount.point, "CloudOS", "Boot", name), vhdx.CreateOptions{
		VirtualDiskSize: info.VirtualDiskSize, LogicalSectorSize: info.LogicalSectorSize,
		PhysicalSectorSize: info.PhysicalSectorSize, VirtualDiskID: info.VirtualDiskID,
		Parent: &vhdx.ParentSpec{DataWriteGUID: info.DataWriteGUID, RelativePath: `.\` + parent.name},
	})
}

func (mount versionMount) checkSpace(virtualBytes uint64) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(mount.point, &stat); err != nil || stat.Bsize <= 0 || stat.Bavail > stat.Blocks {
		return fmt.Errorf("cannot establish available WINCACHE space: %v", err)
	}
	const startupReserve = 16 << 30
	required := virtualBytes + virtualBytes/64 + startupReserve + 2*maxTemplate
	blocks := (required + uint64(stat.Bsize) - 1) / uint64(stat.Bsize)
	if stat.Bavail < blocks {
		available := stat.Bavail * uint64(stat.Bsize)
		return fmt.Errorf("insufficient WINCACHE space: need %d bytes free, have %d (short by %d): %w", required, available, required-available, syscall.ENOSPC)
	}
	return nil
}

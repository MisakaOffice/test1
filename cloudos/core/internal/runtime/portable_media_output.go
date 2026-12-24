package runtime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	portableVolumeMargin   = 1 << 20
	portableScratchReserve = 1 << 30
)

type portableOutputOps struct {
	available func(string) (uint64, error)
	publish   func(string, string) error
	sync      func() error
	recheck   func() error
}

func writePortableOutput(ctx context.Context, volume, local, name string, maxBytes, singleLimit, partLimit int64, ops portableOutputOps, callback func(string) error) (retErr error) {
	indexName := strings.TrimSuffix(name, portableImageSuffix) + portableIndexSuffix
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ops.recheck()
	}
	if err := check(); err != nil {
		return err
	}
	if err := portableDestinationsAbsent(volume, name, indexName); err != nil {
		return err
	}
	localStage := maxBytes > singleLimit
	if err := checkPortableSpace(ops.available, volume, uint64(maxBytes)+portableVolumeMargin, false); err != nil {
		return err
	}
	if localStage {
		if err := checkPortableSpace(ops.available, local, uint64(maxBytes)+portableScratchReserve, true); err != nil {
			return err
		}
	}
	work, err := os.MkdirTemp(volume, ".cloudos-write-")
	if err != nil {
		return err
	}
	defer func() {
		if err := removePortableWorkspace(work); err != nil {
			retErr = errors.Join(retErr, err)
		}
		if err := ops.sync(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("移动卷同步未确认，请勿直接拔出: %w", err))
		}
	}()
	stage := work
	if localStage {
		stage, err = os.MkdirTemp(local, ".cloudos-compressed-")
		if err != nil {
			return fmt.Errorf("无法创建 FAT32 本机压缩暂存，请使用 NTFS 或 exFAT 移动盘: %w", err)
		}
		defer func() { retErr = errors.Join(retErr, removePortableWorkspace(stage)) }()
	}
	stagedImage := filepath.Join(stage, "bundle.qcow2")
	if err := check(); err != nil {
		return err
	}
	if err := callback(stagedImage); err != nil {
		required, location, scratch := uint64(maxBytes)+portableVolumeMargin, volume, false
		if localStage {
			required, location, scratch = uint64(maxBytes)+portableScratchReserve, local, true
		}
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			if spaceErr := checkPortableSpaceAfterFailure(ops.available, location, stagedImage, required, scratch, err); spaceErr != nil {
				return spaceErr
			}
		}
		return err
	}
	if err := check(); err != nil {
		return err
	}
	source, info, err := openPortableExport(stagedImage, maxBytes)
	if err != nil {
		return err
	}
	defer source.Close()
	if localStage {
		if err := checkPortableSpace(ops.available, volume, uint64(info.Size())+portableVolumeMargin, false); err != nil {
			return err
		}
		defer func() {
			if isPortableDiskFull(retErr) {
				retErr = errors.Join(retErr, errors.New("移动卷复制空间耗尽，请使用容量更大的 NTFS 或 exFAT 移动盘"))
			}
		}()
	}
	publish := func(staged, destination string) error {
		if err := check(); err != nil {
			return err
		}
		if err := portableDestinationsAbsent(volume, name, indexName); err != nil {
			return err
		}
		info, err := os.Lstat(staged)
		if err != nil {
			return err
		}
		final := filepath.Join(volume, destination)
		if err := ops.publish(staged, final); err != nil {
			return err
		}
		if err := ops.sync(); err != nil {
			return errors.Join(fmt.Errorf("移动卷提交未同步，请勿直接拔出: %w", err), removeOwnedPortableFile(final, info))
		}
		return nil
	}
	if info.Size() > singleLimit {
		return writePortableSplit(ctx, source, info, volume, work, indexName, partLimit, check, ops.sync, publish)
	}
	if localStage {
		stagedImage = filepath.Join(work, "bundle.qcow2")
		if err := copyPortableFile(ctx, stagedImage, source, info); err != nil {
			return err
		}
	} else if err := source.Sync(); err != nil {
		return err
	}
	return publish(stagedImage, name)
}

func portableDestinationsAbsent(volume string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(volume, name)
		if _, err := os.Lstat(path); err == nil {
			return &os.PathError{Op: "publish", Path: name, Err: os.ErrExist}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func checkPortableSpace(available func(string) (uint64, error), dir string, required uint64, local bool) error {
	free, err := available(dir)
	location := "移动卷"
	recommendation := "请使用容量更大的 NTFS 或 exFAT 移动盘"
	if local {
		location = "FAT32 本机压缩暂存（含 1 GiB 系统预留）"
		recommendation = "请使用 NTFS 或 exFAT 移动盘，避免本机暂存"
	}
	if err != nil {
		return fmt.Errorf("无法检查%s空间；%s: %w", location, recommendation, err)
	}
	if free < required {
		return &Error{Code: "insufficient-space", Operation: "preflight portable export", Err: fmt.Errorf("%s需要至少 %d 字节，仅有 %d 字节，缺少 %d 字节；%s", location, required, free, required-free, recommendation)}
	}
	return nil
}

func checkPortableSpaceAfterFailure(available func(string) (uint64, error), dir, stage string, required uint64, local bool, cause error) error {
	if errors.Is(cause, os.ErrExist) {
		return nil
	}
	if current, err := os.Lstat(stage); err == nil && current.Mode().IsRegular() && current.Size() > 0 {
		used := uint64(current.Size())
		if used < required {
			required -= used
		}
	}
	spaceErr := checkPortableSpace(available, dir, required, local)
	var shortfall *Error
	if errors.As(spaceErr, &shortfall) && shortfall.Code == "insufficient-space" {
		return errors.Join(spaceErr, cause)
	}
	if !isPortableDiskFull(cause) && !strings.Contains(strings.ToLower(cause.Error()), "no space left on device") {
		return nil
	}
	location := "移动卷空间耗尽，请使用容量更大的 NTFS 或 exFAT 移动盘"
	if local {
		location = "FAT32 本机压缩暂存空间耗尽，请使用 NTFS 或 exFAT 移动盘"
	}
	return &Error{Code: "insufficient-space", Operation: "stage portable export", Err: errors.Join(errors.New(location), cause)}
}

func isPortableDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || importMediaPlatformDiskFull(err)
}

func openPortableExport(name string, maxBytes int64) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil, nil, fmt.Errorf("export must be a nonempty regular file and at most %d bytes (got %d)", maxBytes, info.Size())
	}
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	current, err := file.Stat()
	if err != nil || !os.SameFile(info, current) || current.Size() != info.Size() {
		return nil, nil, errors.Join(errors.New("staged export changed while opening"), err, file.Close())
	}
	return file, info, nil
}

func copyPortableFile(ctx context.Context, destination string, source *os.File, info os.FileInfo) error {
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = copyImportMediaStream(ctx, output, source, info.Size())
	if err == nil {
		err = errors.Join(output.Sync(), unchangedPortableFile(source, info))
	}
	return errors.Join(err, output.Close())
}

func writePortableSplit(ctx context.Context, source *os.File, info os.FileInfo, volume, work, name string, partSize int64, check, syncVolume func() error, publish func(string, string) error) (retErr error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	index := portableIndex{Version: 1, Committed: true, Set: hex.EncodeToString(nonce[:]), SizeBytes: info.Size()}
	whole := sha256.New()
	type ownedPart struct {
		path string
		info os.FileInfo
	}
	var created []ownedPart
	committed := false
	defer func() {
		if !committed {
			for _, part := range created {
				retErr = errors.Join(retErr, removeOwnedPortableFile(part.path, part.info))
			}
		}
	}()
	for remaining := info.Size(); remaining > 0; {
		if err := check(); err != nil {
			return err
		}
		part := portablePart{Name: portablePartName(name, index.Set, len(index.Parts)+1), SizeBytes: min(remaining, partSize)}
		path := filepath.Join(volume, part.Name)
		output, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		createdInfo, err := output.Stat()
		if err != nil {
			return errors.Join(err, output.Close())
		}
		created = append(created, ownedPart{path, createdInfo})
		part.SHA256, err = copyImportMediaStream(ctx, io.MultiWriter(output, whole), source, part.SizeBytes)
		if err == nil {
			err = output.Sync()
		}
		if err := errors.Join(err, output.Close()); err != nil {
			return err
		}
		index.Parts = append(index.Parts, part)
		remaining -= part.SizeBytes
	}
	if err := unchangedPortableFile(source, info); err != nil {
		return err
	}
	index.SHA256 = hex.EncodeToString(whole.Sum(nil))
	data, err := json.Marshal(index)
	if err != nil || len(data)+1 > portableMaxIndexBytes {
		return errors.Join(errors.New("portable split index exceeds its format limit"), err)
	}
	stagedIndex := filepath.Join(work, "bundle.index")
	file, err := os.OpenFile(stagedIndex, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := syncVolume(); err != nil {
		return err
	}
	if err := publish(stagedIndex, name); err != nil {
		return err
	}
	committed = true
	return nil
}

func removeOwnedPortableFile(path string, expected os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(current, expected) {
		return fmt.Errorf("refusing to remove a replaced portable file: %s", filepath.Base(path))
	}
	return os.Remove(path)
}

func removePortableWorkspace(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		err = errors.Join(err, os.Remove(filepath.Join(dir, entry.Name())))
	}
	return errors.Join(err, os.Remove(dir))
}

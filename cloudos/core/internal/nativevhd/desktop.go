package nativevhd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/desktop/snapshotprogress"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const desktopStageName = ".restore.vhdx"
const maxDesktopPadding = 320 * vhdx.MiB

type DesktopCaptureOptions struct {
	Progress   func(done, total int64)
	CheckSpace func(size int64) error
}

func (manager Manager) CaptureDesktop(ctx context.Context, selection Selection, output *os.File) error {
	return manager.CaptureDesktopWithOptions(ctx, selection, output, DesktopCaptureOptions{})
}

func (manager Manager) CaptureDesktopWithOptions(ctx context.Context, selection Selection, output *os.File, options DesktopCaptureOptions) (retErr error) {
	cache, child, err := manager.openDesktop(ctx, selection, false)
	if err != nil {
		return err
	}
	defer cache.close()
	dir, stat, err := cache.desktopFile(output)
	if err != nil {
		return err
	}
	defer dir.Close()
	if stat.Size() != 0 || os.SameFile(stat, child.stat) {
		return errors.New("desktop capture output must be an empty file separate from the active VHDX")
	}
	size := uint64(child.FileSize)
	switch err := sameVolume(cache.root, output); {
	case err == nil:
		if err := cache.need(size + cache.growth(child)); err != nil {
			return err
		}
	case errors.Is(err, errCrossVolume):
		free, err := freeSpace(dir)
		if err != nil {
			return fmt.Errorf("query desktop capture capacity: %w", err)
		}
		if size > free {
			return &CapacityError{RequiredBytes: size, AvailableBytes: free}
		}
	default:
		return err
	}
	if options.CheckSpace != nil {
		if err := options.CheckSpace(child.FileSize); err != nil {
			return err
		}
	}
	writer := snapshotprogress.Track(io.NewOffsetWriter(output, 0), child.FileSize, options.Progress)
	written, err := cache.copyDesktopChild(ctx, writer, activeName, child, 1)
	if written > 0 {
		defer func() {
			if retErr != nil {
				retErr = errors.Join(retErr, output.Truncate(0), output.Sync())
			}
		}()
	}
	if err != nil {
		return err
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if options.CheckSpace != nil {
		if err := options.CheckSpace(0); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if options.Progress != nil {
		options.Progress(written, child.FileSize)
	}
	return ctx.Err()
}

func (manager Manager) RestoreDesktop(ctx context.Context, selection Selection, input *os.File, expectedSHA string) (retErr error) {
	if !digestPattern.MatchString(expectedSHA) {
		return errors.New("invalid desktop checkpoint SHA-256")
	}
	cache, child, err := manager.openDesktop(ctx, selection, true)
	if err != nil {
		return err
	}
	defer cache.close()
	base, err := cache.loadBase(ctx, selection)
	if err != nil {
		return err
	}
	dir, stat, err := cache.desktopFile(input)
	if err != nil {
		return err
	}
	defer dir.Close()
	if os.SameFile(stat, child.stat) {
		return errors.New("desktop checkpoint aliases the active VHDX")
	}
	if err := checkDesktopSize(stat.Size(), base); err != nil {
		return err
	}
	beforeSHA, err := cache.desktopChildSHA(ctx, activeName, child, 1)
	if err != nil {
		return err
	}
	if beforeSHA == expectedSHA {
		return copyDesktopCheckpoint(ctx, io.Discard, input, stat, expectedSHA)
	}
	if err := cache.need(uint64(stat.Size()) + cache.growth(child)); err != nil {
		return err
	}
	entry := journal{
		Schema: restoreJournalSchema, ID: rand.Text(), From: &selection, To: selection,
		Before: stamp(child), BeforeSHA256: beforeSHA, AfterSHA256: expectedSHA,
	}
	if exists, err := present(cache.boot, entry.preserved()); err != nil || exists {
		return errors.Join(err, errors.New("refusing to replace a preserved working child"))
	}
	stage, err := cache.boot.OpenFile(desktopStageName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	keepStage := false
	defer func() {
		if !keepStage {
			if err := removeStage(cache.boot, desktopStageName); err != nil {
				retErr = errors.Join(retErr, ErrRecoveryPending, err)
			}
		}
	}()
	copyErr := copyDesktopCheckpoint(ctx, stage, input, stat, expectedSHA)
	if copyErr == nil {
		copyErr = stage.Sync()
	}
	if err := errors.Join(copyErr, stage.Close()); err != nil {
		return err
	}
	incoming, err := cache.verifyChild(selection, base, desktopStageName, 1)
	if err != nil {
		return err
	}
	if err := cache.checkChildAllocation(ctx, desktopStageName, incoming, 1); err != nil {
		return err
	}
	if err := cache.need(max(cache.growth(child), cache.growth(incoming))); err != nil {
		return err
	}
	entry.After = stamp(incoming)
	if !entry.valid() {
		return errors.New("invalid desktop checkpoint VHDX identity")
	}
	if err := syncDirectory(cache.boot); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeJSON(cache.boot, journalName, entry, false); err != nil {
		found, probeErr := present(cache.boot, journalName)
		keepStage = found || probeErr != nil
		if keepStage {
			return errors.Join(ErrRecoveryPending, err, probeErr)
		}
		return err
	}
	keepStage = true
	if err := cache.finish(ctx, entry); err != nil {
		return errors.Join(ErrRecoveryPending, err)
	}
	return nil
}

func (manager Manager) openDesktop(ctx context.Context, selection Selection, write bool) (_ *store, _ *childImage, retErr error) {
	if !selection.valid() {
		return nil, nil, errors.New("invalid system ID, version, or role")
	}
	cache, err := manager.openCache(ctx, write, false)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if retErr != nil {
			cache.close()
		}
	}()
	cache.fullVerification = true
	if err := cache.requireNoJournal(); err != nil {
		return nil, nil, err
	}
	current, err := cache.readCurrent()
	if err != nil {
		return nil, nil, err
	}
	if current == nil || *current != selection {
		return nil, nil, ErrNotActive
	}
	if err := cache.requireNoParked(selection); err != nil {
		return nil, nil, err
	}
	base, err := cache.loadBase(ctx, selection)
	if err != nil {
		return nil, nil, err
	}
	child, err := cache.verifyChild(selection, base, activeName, 1)
	if err != nil {
		return nil, nil, err
	}
	if !stamp(child).valid() {
		return nil, nil, errors.New("invalid active VHDX identity")
	}
	if err := checkDesktopSize(child.FileSize, base); err != nil {
		return nil, nil, err
	}
	if err := cache.checkChildAllocation(ctx, activeName, child, 1); err != nil {
		return nil, nil, err
	}
	if _, err := cache.blank(ctx, selection, base, false); err != nil {
		return nil, nil, err
	}
	return cache, child, ctx.Err()
}

func (cache *store) desktopFile(file *os.File) (_ *os.Root, _ fs.FileInfo, retErr error) {
	if file == nil {
		return nil, nil, errors.New("a local desktop checkpoint file is required")
	}
	path, err := filepath.Abs(file.Name())
	if err != nil {
		return nil, nil, err
	}
	name := filepath.Base(path)
	if !sourceComponent(name) || !allowedSourcePath(cache.root.Name(), path) {
		return nil, nil, errors.New("desktop checkpoint must not be in Boot, Bases, or UserData")
	}
	dir, err := openLocalDirectory(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if retErr != nil {
			dir.Close()
		}
	}()
	if !allowedSourcePath(cache.root.Name(), filepath.Join(dir.Name(), name)) {
		return nil, nil, errors.New("desktop checkpoint must not be in Boot, Bases, or UserData")
	}
	stat, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !stat.Mode().IsRegular() || !plain(stat) {
		return nil, nil, errors.New("desktop checkpoint must be a plain regular file")
	}
	if _, err := regularProperties(dir, file, stat, 1); err != nil {
		return nil, nil, err
	}
	lock, err := cache.lock.Stat()
	if err != nil {
		return nil, nil, err
	}
	if os.SameFile(stat, lock) {
		return nil, nil, errors.New("desktop checkpoint aliases the cache lock")
	}
	return dir, stat, nil
}

func checkDesktopSize(size int64, base baseImage) error {
	limit := childSpace(base.info.VirtualDiskSize, base.info.LogicalSectorSize, vhdx.MiB) + maxDesktopPadding
	if size < 4*vhdx.MiB || uint64(size) > limit {
		return fmt.Errorf("desktop VHDX byte size %d is outside the bounds for its fixed base", size)
	}
	return nil
}

func (cache *store) copyDesktopChild(ctx context.Context, dst io.Writer, name string, child *childImage, links uint64) (int64, error) {
	file, props, err := openRegular(cache.boot, name, os.O_RDONLY, links)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if props.links != links || !sameSnapshot(child.stat, stat) || stat.Size() != child.FileSize {
		return 0, fmt.Errorf("%q changed before copying its VHDX bytes", name)
	}
	count, err := copyDesktopBytes(ctx, dst, file, stat)
	if err != nil {
		return count, err
	}
	current, err := cache.boot.Lstat(name)
	if err == nil && !sameSnapshot(stat, current) {
		err = fmt.Errorf("%q changed while copying its VHDX bytes", name)
	}
	return count, err
}

func (cache *store) desktopChildSHA(ctx context.Context, name string, child *childImage, links uint64) (string, error) {
	hash := sha256.New()
	if _, err := cache.copyDesktopChild(ctx, hash, name, child, links); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func copyDesktopCheckpoint(ctx context.Context, dst io.Writer, input *os.File, stat fs.FileInfo, expectedSHA string) error {
	hash := sha256.New()
	if _, err := copyDesktopBytes(ctx, io.MultiWriter(dst, hash), input, stat); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != expectedSHA {
		return errors.New("desktop checkpoint SHA-256 does not match")
	}
	return ctx.Err()
}

func copyDesktopBytes(ctx context.Context, dst io.Writer, src *os.File, before fs.FileInfo) (int64, error) {
	count, err := io.Copy(dst, contextReader{ctx, io.NewSectionReader(src, 0, before.Size())})
	if err != nil {
		return count, err
	}
	after, err := src.Stat()
	if err != nil {
		return count, err
	}
	if count != before.Size() || !sameSnapshot(before, after) {
		return count, fmt.Errorf("%q changed while copying its bytes", src.Name())
	}
	return count, ctx.Err()
}

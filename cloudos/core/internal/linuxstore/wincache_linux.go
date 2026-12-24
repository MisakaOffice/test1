//go:build linux

package linuxstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func exclusiveImage(_ *os.File, info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Nlink == 1
}

func defaultWorkingLayerDriver() WorkingLayerDriver {
	if os.Geteuid() == 0 {
		return LoopExt4WorkingLayer{}
	}
	return DirWorkingLayer{}
}

type LoopExt4WorkingLayer struct{}

func (LoopExt4WorkingLayer) EnsureLayer(ctx context.Context, cacheRoot *os.Root, cacheDir, relBase string, virtualBytes int64) error {
	if cacheDir == "" {
		return errors.New("missing cacheDir for ext4 working-layer image")
	}
	parent := path.Dir(relBase)
	if parent != "." && parent != "" {
		parts := strings.Split(parent, "/")
		cur := ""
		for _, p := range parts {
			if p == "" {
				continue
			}
			if cur == "" {
				cur = p
			} else {
				cur = path.Join(cur, p)
			}
			if err := cacheRoot.Mkdir(cur, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
	}
	imgRel := relBase + ".ext4"
	imgHost := filepath.Join(cacheDir, filepath.FromSlash(imgRel))
	if info, err := cacheRoot.Lstat(imgRel); err == nil {
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return errors.New("working-layer image is not a regular file")
		}
		if out, err := exec.CommandContext(ctx, "e2fsck", "-fn", imgHost).CombinedOutput(); err != nil {
			return fmt.Errorf("existing working-layer ext4 check failed: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	const minBytes int64 = 512 << 20
	if virtualBytes < minBytes {
		virtualBytes = minBytes
	}
	const block int64 = 1 << 20
	if rem := virtualBytes % block; rem != 0 {
		virtualBytes += block - rem
	}
	tmpRel := imgRel + ".tmp"
	tmpHost := filepath.Join(cacheDir, filepath.FromSlash(tmpRel))
	_ = cacheRoot.Remove(tmpRel)
	f, err := cacheRoot.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	err = f.Truncate(virtualBytes)
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = cacheRoot.Remove(tmpRel)
		return err
	}
	if out, err := exec.CommandContext(ctx, "mkfs.ext4", "-q", "-F", "-O", "^has_journal,extents", "-m", "0", tmpHost).CombinedOutput(); err != nil {
		_ = cacheRoot.Remove(tmpRel)
		return fmt.Errorf("mkfs.ext4 working layer: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "e2fsck", "-fn", tmpHost).CombinedOutput(); err != nil {
		_ = cacheRoot.Remove(tmpRel)
		return fmt.Errorf("verify formatted working layer: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err := cacheRoot.Rename(tmpRel, imgRel); err != nil {
		_ = cacheRoot.Remove(tmpRel)
		return err
	}
	return nil
}

func waitLoopDetached(loopDev string) {
	if loopDev == "" {
		return
	}
	backing := "/sys/class/block/" + filepath.Base(loopDev) + "/loop/backing_file"
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(backing); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func withReadOnlyWorkingLayerMount(ctx context.Context, imgHost string, use func(mnt string) error) error {
	mnt, err := os.MkdirTemp("/run", "cloudos-wincache-layer-*")
	if err != nil {
		return err
	}
	defer os.Remove(mnt)
	rawLoop, err := exec.CommandContext(ctx, "losetup", "--find", "--show", "--read-only", imgHost).CombinedOutput()
	if err != nil {
		return fmt.Errorf("attach working-layer loop: %w: %s", err, strings.TrimSpace(string(rawLoop)))
	}
	loopDev := strings.TrimSpace(string(rawLoop))
	mounted := false
	defer func() {
		if mounted {
			_ = syscall.Unmount(mnt, 0)
		}
		if loopDev != "" {
			_ = exec.Command("losetup", "-d", loopDev).Run()
			waitLoopDetached(loopDev)
		}
	}()
	if err := syscall.Mount(loopDev, mnt, "ext4", syscall.MS_RDONLY|syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC, "noload"); err != nil {
		return fmt.Errorf("mount working-layer loop: %w", err)
	}
	mounted = true
	return use(mnt)
}

func (LoopExt4WorkingLayer) HasUpperChanges(ctx context.Context, cacheRoot *os.Root, cacheDir, relBase string) (bool, error) {
	imgRel := relBase + ".ext4"
	info, err := cacheRoot.Lstat(imgRel)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errors.New("working-layer image is not a regular file")
	}
	imgHost := filepath.Join(cacheDir, filepath.FromSlash(imgRel))
	var has bool
	err = withReadOnlyWorkingLayerMount(ctx, imgHost, func(mnt string) error {
		entries, rErr := os.ReadDir(filepath.Join(mnt, "upper"))
		if errors.Is(rErr, os.ErrNotExist) {
			return nil
		}
		if rErr != nil {
			return rErr
		}
		has = len(entries) > 0
		return nil
	})
	return has, err
}

func (LoopExt4WorkingLayer) WithMountedUpper(ctx context.Context, cacheRoot *os.Root, cacheDir, relBase string, use func(upperDir string) error) error {
	imgRel := relBase + ".ext4"
	if info, err := cacheRoot.Lstat(imgRel); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNoWorkingLayer
		}
		return err
	} else if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("unsafe working-layer image")
	}
	imgHost := filepath.Join(cacheDir, filepath.FromSlash(imgRel))
	return withReadOnlyWorkingLayerMount(ctx, imgHost, func(mnt string) error {
		upper := filepath.Join(mnt, "upper")
		entries, err := os.ReadDir(upper)
		if errors.Is(err, os.ErrNotExist) || (err == nil && len(entries) == 0) {
			return ErrNoWorkingLayer
		}
		if err != nil {
			return err
		}
		return use(upper)
	})
}

func (LoopExt4WorkingLayer) RemoveLayer(cacheRoot *os.Root, relBase string) error {
	err1 := cacheRoot.Remove(relBase + ".ext4")
	if errors.Is(err1, os.ErrNotExist) {
		err1 = nil
	}
	err2 := cacheRoot.RemoveAll(relBase)
	return errors.Join(err1, err2)
}

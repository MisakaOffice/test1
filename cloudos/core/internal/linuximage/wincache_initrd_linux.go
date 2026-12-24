//go:build linux

package linuximage

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	DefaultRootHelperPath     = "/usr/local/libexec/cloudos-linux-root"
	DefaultShutdownHelperPath = "/usr/local/libexec/cloudos-linux-shutdown"
)

func winCacheSuffix(ctx context.Context, rootExt4Path, rootHelperPath, shutdownHelperPath string) ([]byte, error) {
	if rootHelperPath == "" {
		rootHelperPath = DefaultRootHelperPath
	}
	if shutdownHelperPath == "" {
		shutdownHelperPath = DefaultShutdownHelperPath
	}
	helperBytes, shutdownBytes, err := ReadWinCacheHelpers(rootHelperPath, shutdownHelperPath)
	if err != nil {
		return nil, err
	}
	extras, err := extractNTFS3ModuleFromRootExt4(ctx, rootExt4Path)
	if err != nil {
		return nil, err
	}
	return desktopSuffix(helperBytes, shutdownBytes, extras)
}

func ValidateWinCacheSlot(ctx context.Context, _, initrdPath, rootExt4Path string) error {
	file, err := os.Open(initrdPath)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	suffix, err := winCacheSuffix(ctx, rootExt4Path, "", "")
	if err != nil {
		return err
	}
	match, err := matchesDesktopSuffix(file, info.Size(), suffix)
	if err != nil {
		return err
	}
	if !match {
		return errors.New("此映像需要适配 WINCACHE，请先用移动盘导入到同版本双池参考机，再发起同传")
	}
	return nil
}

func UpgradeSlotInitrdForWinCache(ctx context.Context, initrdPath, rootExt4Path, rootHelperPath, shutdownHelperPath string) error {
	suffix, err := winCacheSuffix(ctx, rootExt4Path, rootHelperPath, shutdownHelperPath)
	if err != nil {
		return err
	}
	origFile, err := os.OpenFile(initrdPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer origFile.Close()
	info, err := origFile.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("expected an exclusive initrd staging file")
	}
	outFile, err := os.CreateTemp(filepath.Dir(initrdPath), ".wincache-initrd-*")
	if err != nil {
		return err
	}
	tmpPath := outFile.Name()
	defer os.Remove(tmpPath)
	writeErr := writeDesktopSuffix(outFile, origFile, suffix)
	if writeErr == nil {
		writeErr = outFile.Sync()
	}
	writeErr = errors.Join(writeErr, outFile.Close(), ctx.Err())
	if writeErr != nil {
		return writeErr
	}
	return os.Rename(tmpPath, initrdPath)
}

func extractNTFS3ModuleFromRootExt4(ctx context.Context, rootExt4Path string) ([]ExtraInitrdFile, error) {
	mnt, err := os.MkdirTemp("/run", "cloudos-ntfs3-extract-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(mnt)

	rawLoop, err := exec.CommandContext(ctx, "losetup", "--find", "--show", "--read-only", rootExt4Path).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("attach root.ext4 for ntfs3 probe: %w: %s", err, strings.TrimSpace(string(rawLoop)))
	}
	loopDev := strings.TrimSpace(string(rawLoop))
	mounted := false
	defer func() {
		if mounted {
			_ = syscall.Unmount(mnt, 0)
		}
		if loopDev != "" {
			_ = exec.Command("losetup", "-d", loopDev).Run()
			backing := "/sys/class/block/" + filepath.Base(loopDev) + "/loop/backing_file"
			for i := 0; i < 100; i++ {
				if _, sErr := os.Stat(backing); os.IsNotExist(sErr) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}()
	if err := syscall.Mount(loopDev, mnt, "ext4", syscall.MS_RDONLY|syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC, "noload"); err != nil {
		return nil, fmt.Errorf("mount root.ext4 for ntfs3 probe: %w", err)
	}
	mounted = true

	var matches []string
	for _, pattern := range []string{
		filepath.Join(mnt, "lib/modules/*/kernel/fs/ntfs3/ntfs3.ko*"),
		filepath.Join(mnt, "usr/lib/modules/*/kernel/fs/ntfs3/ntfs3.ko*"),
	} {
		found, _ := filepath.Glob(pattern)
		matches = append(matches, found...)
	}
	if len(matches) == 0 {
		// Check if ntfs3 is compiled built-in (modules.builtin)
		builtins, _ := filepath.Glob(filepath.Join(mnt, "lib/modules/*/modules.builtin"))
		builtins2, _ := filepath.Glob(filepath.Join(mnt, "usr/lib/modules/*/modules.builtin"))
		for _, b := range append(builtins, builtins2...) {
			if raw, rErr := os.ReadFile(b); rErr == nil && bytes.Contains(raw, []byte("ntfs3.ko")) {
				return nil, nil
			}
		}
		return nil, errors.New("guest Linux image does not contain kernel ntfs3 driver (required for WINCACHE storage)")
	}
	sort.Strings(matches)
	chosen := matches[len(matches)-1]
	rawMod, err := os.ReadFile(chosen)
	if err != nil {
		return nil, err
	}
	base := filepath.Base(chosen)
	switch {
	case strings.HasSuffix(base, ".ko"):
		return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko", Mode: 0100644, Data: rawMod}}, nil
	case strings.HasSuffix(base, ".ko.gz"):
		gr, gErr := gzip.NewReader(bytes.NewReader(rawMod))
		if gErr == nil {
			plain, rErr := io.ReadAll(gr)
			_ = gr.Close()
			if rErr == nil && len(plain) > 0 {
				return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko", Mode: 0100644, Data: plain}}, nil
			}
		}
		return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko.gz", Mode: 0100644, Data: rawMod}}, nil
	case strings.HasSuffix(base, ".ko.zst"):
		if zstdBin, lErr := exec.LookPath("zstd"); lErr == nil {
			cmd := exec.CommandContext(ctx, zstdBin, "-dc")
			cmd.Stdin = bytes.NewReader(rawMod)
			if plain, dErr := cmd.Output(); dErr == nil && len(plain) > 0 {
				return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko", Mode: 0100644, Data: plain}}, nil
			}
		}
		return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko.zst", Mode: 0100644, Data: rawMod}}, nil
	case strings.HasSuffix(base, ".ko.xz"):
		if xzBin, lErr := exec.LookPath("xz"); lErr == nil {
			cmd := exec.CommandContext(ctx, xzBin, "-dc")
			cmd.Stdin = bytes.NewReader(rawMod)
			if plain, dErr := cmd.Output(); dErr == nil && len(plain) > 0 {
				return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko", Mode: 0100644, Data: plain}}, nil
			}
		}
		return []ExtraInitrdFile{{Name: "cloudos-ntfs3.ko.xz", Mode: 0100644, Data: rawMod}}, nil
	default:
		return nil, fmt.Errorf("unsupported ntfs3 kernel module format %q", base)
	}
}

//go:build linux

package linuxstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func defaultPlatformMerger() RootMerger {
	return LoopExt4Merger{}
}

func isOverlayWhiteout(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Mode&syscall.S_IFMT) == syscall.S_IFCHR && stat.Rdev == 0
}

func isOpaqueDir(path string, _ fs.FileInfo) (bool, error) {
	if _, err := os.Lstat(filepath.Join(path, ".wh..wh..opq")); err == nil {
		return true, nil
	}
	val, err := lgetxattr(path, "trusted.overlay.opaque")
	if err == nil && string(val) == "y" {
		return true, nil
	}
	if sidecar, sideErr := readSidecarXattrs(path); sideErr == nil && sidecar["trusted.overlay.opaque"] == "y" {
		return true, nil
	}
	return false, nil
}

func hardlinkKey(info fs.FileInfo) (uint64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.IsDir() || stat.Nlink <= 1 {
		return 0, false
	}
	return stat.Ino, true
}

func copySpecialNode(_ string, dst string, info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("missing stat_t for special node")
	}
	return syscall.Mknod(dst, stat.Mode, int(stat.Rdev))
}

func copyOwnership(info fs.FileInfo, dst string) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || os.Geteuid() != 0 {
		return nil
	}
	return os.Lchown(dst, int(stat.Uid), int(stat.Gid))
}

func copyXattrs(src, dst string) error {
	names, err := llistxattr(src)
	if err == nil {
		for _, name := range names {
			if strings.HasPrefix(name, "trusted.overlay.") {
				continue
			}
			val, getErr := lgetxattr(src, name)
			if getErr != nil {
				return getErr
			}
			if setErr := lsetxattr(dst, name, val); setErr != nil {
				if os.Geteuid() != 0 && (strings.HasPrefix(name, "security.") || strings.HasPrefix(name, "trusted.")) {
					if err := mergeSidecarXattr(dst, name, val); err != nil {
						return err
					}
					continue
				}
				return setErr
			}
		}
	}
	if sidecar, sideErr := readSidecarXattrs(src); sideErr == nil && len(sidecar) > 0 {
		for k, v := range sidecar {
			if strings.HasPrefix(k, "trusted.overlay.") {
				continue
			}
			if os.Geteuid() == 0 {
				if setErr := lsetxattr(dst, k, []byte(v)); setErr == nil {
					continue
				}
			}
			if err := mergeSidecarXattr(dst, k, []byte(v)); err != nil {
				return err
			}
		}
	}
	return nil
}

func readPortableXattrs(path string) (map[string]string, error) {
	records := map[string]string{}
	if names, err := llistxattr(path); err == nil {
		for _, name := range names {
			if strings.HasPrefix(name, "trusted.overlay.") {
				continue
			}
			if val, getErr := lgetxattr(path, name); getErr == nil {
				records["SCHILY.xattr."+name] = string(val)
			}
		}
	}
	if sidecar, err := readSidecarXattrs(path); err == nil {
		for k, v := range sidecar {
			if !strings.HasPrefix(k, "trusted.overlay.") {
				records["SCHILY.xattr."+k] = v
			}
		}
	}
	if len(records) == 0 {
		return nil, nil
	}
	return records, nil
}

func writePortableXattrs(path string, pax map[string]string) error {
	for k, v := range pax {
		name, ok := strings.CutPrefix(k, "SCHILY.xattr.")
		if !ok {
			continue
		}
		if os.Geteuid() == 0 {
			if err := lsetxattr(path, name, []byte(v)); err == nil {
				continue
			}
		}
		if err := mergeSidecarXattr(path, name, []byte(v)); err != nil {
			return err
		}
	}
	return nil
}

func readSidecarXattrs(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path + ".cloudos-xattr")
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func mergeSidecarXattr(path, key string, val []byte) error {
	m, _ := readSidecarXattrs(path)
	if m == nil {
		m = map[string]string{}
	}
	m[key] = string(val)
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".cloudos-xattr", raw, 0600)
}

func llistxattr(path string) ([]string, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	size, _, errno := syscall.Syscall(syscall.SYS_LLISTXATTR, uintptr(unsafe.Pointer(p)), 0, 0)
	if errno != 0 {
		return nil, errno
	}
	if size == 0 {
		return nil, nil
	}
	buf := make([]byte, size)
	n, _, errno := syscall.Syscall(syscall.SYS_LLISTXATTR, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), size)
	if errno != 0 {
		return nil, errno
	}
	var out []string
	for _, item := range bytes.Split(buf[:n], []byte{0}) {
		if len(item) > 0 {
			out = append(out, string(item))
		}
	}
	return out, nil
}

func lgetxattr(path, attr string) ([]byte, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	a, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return nil, err
	}
	size, _, errno := syscall.Syscall6(syscall.SYS_LGETXATTR, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(a)), 0, 0, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	if size == 0 {
		return []byte{}, nil
	}
	buf := make([]byte, size)
	n, _, errno := syscall.Syscall6(syscall.SYS_LGETXATTR, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(&buf[0])), size, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	return buf[:n], nil
}

func lsetxattr(path, attr string, val []byte) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	a, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return err
	}
	var valPtr uintptr
	if len(val) > 0 {
		valPtr = uintptr(unsafe.Pointer(&val[0]))
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_LSETXATTR, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(a)), valPtr, uintptr(len(val)), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

type LoopExt4Merger struct{}

func (LoopExt4Merger) Merge(ctx context.Context, in MergeInput) (result error) {
	if err := resolveAtomicBootPair(ctx, in); err != nil {
		return err
	}
	if err := copyVerifiedRegularFile(ctx, in.BaseRootPath, in.OutRootPath); err != nil {
		return fmt.Errorf("clone base root: %w", err)
	}
	defer func() {
		if result != nil {
			_ = os.Remove(in.OutRootPath)
			_ = os.Remove(in.OutKernelPath)
			_ = os.Remove(in.OutInitrdPath)
		}
	}()
	if out, err := exec.CommandContext(ctx, "e2fsck", "-fn", in.OutRootPath).CombinedOutput(); err != nil {
		return fmt.Errorf("base ext4 check failed before merge: %w: %s", err, strings.TrimSpace(string(out)))
	}
	mnt, err := os.MkdirTemp("", "cloudos-ext4mnt-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(mnt)
	rawLoop, err := exec.CommandContext(ctx, "losetup", "--find", "--show", in.OutRootPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("attach loop for V1 merge: %w: %s", err, strings.TrimSpace(string(rawLoop)))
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
	if err := syscall.Mount(loopDev, mnt, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return fmt.Errorf("mount staging ext4: %w", err)
	}
	mounted = true
	if err := OverlayTreeApply(mnt, in.UpperDir); err != nil {
		return fmt.Errorf("apply working layer to V1 ext4: %w", err)
	}
	syscall.Sync()
	if err := syscall.Unmount(mnt, 0); err != nil {
		return fmt.Errorf("unmount merged V1 ext4: %w", err)
	}
	mounted = false
	detachedDev := loopDev
	if out, err := exec.CommandContext(ctx, "losetup", "-d", loopDev).CombinedOutput(); err != nil {
		return fmt.Errorf("detach merged V1 loop: %w: %s", err, strings.TrimSpace(string(out)))
	}
	loopDev = ""
	waitLoopDetached(detachedDev)
	if out, err := exec.CommandContext(ctx, "e2fsck", "-fn", in.OutRootPath).CombinedOutput(); err != nil {
		return fmt.Errorf("merged V1 ext4 verification failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return ctx.Err()
}

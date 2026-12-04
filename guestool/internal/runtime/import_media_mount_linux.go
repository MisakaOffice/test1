package runtime

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"
)

const (
	linuxImportMediaMountFlags  = syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	linuxImportMediaUmountFlags = 0x8
)

func withImportMediaVolume(ctx context.Context, id string, use func(importMediaVolume) error) error {
	return runImportMediaMount(ctx, id, "/run", linuxImportMediaMountOps(), use)
}

func linuxImportMediaMountOps() importMediaMountOps {
	return importMediaMountOps{
		resolve:       resolveImportMediaDevice,
		pin:           pinLinuxImportMediaDevice,
		checkExisting: checkExistingLinuxImportMediaMounts,
		attach:        attachLinuxImportMedia,
		openVolume:    openLinuxImportMediaVolume,
		detach:        detachLinuxImportMedia,
	}
}

func pinLinuxImportMediaDevice(device ImportMediaDevice) (*os.File, error) {
	node, err := openLinuxImportMediaAt(linuxImportMediaAtCWD, device.Path, linuxImportMediaPathFD)
	if err != nil {
		return nil, err
	}
	defer node.Close()
	if _, err := statLinuxImportMediaSource(node, device); err != nil {
		return nil, err
	}
	return reopenLinuxImportMediaFD(node, device.Path, 0)
}

func statLinuxImportMediaSource(source *os.File, device ImportMediaDevice) (os.FileInfo, error) {
	info, err := source.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxImportMediaDeviceNumber(uint64(stat.Rdev)) != device.MajorMinor {
		return nil, errors.New("source is not the selected block device")
	}
	return info, nil
}

func linuxImportMediaDeviceNumber(number uint64) string {
	major := (number>>8)&0xfff | (number>>32)&0xfffff000
	minor := number&0xff | (number>>12)&0xffffff00
	return fmt.Sprintf("%d:%d", major, minor)
}

func verifyLinuxImportMediaSource(source *os.File, device ImportMediaDevice) error {
	pinned, err := statLinuxImportMediaSource(source, device)
	if err != nil {
		return err
	}
	current, err := os.Lstat(device.Path)
	if err != nil {
		return err
	}
	stat, ok := current.Sys().(*syscall.Stat_t)
	if !ok || stat.Mode&syscall.S_IFMT != syscall.S_IFBLK || !os.SameFile(pinned, current) || stat.Rdev != pinned.Sys().(*syscall.Stat_t).Rdev {
		return errors.New("selected block device node changed")
	}
	return nil
}

func checkExistingLinuxImportMediaMounts(device ImportMediaDevice) error {
	return visitLinuxImportMediaMounts(func(mount importMediaMountInfo) (bool, error) {
		if mount.readOnly() {
			return false, nil
		}
		if linuxImportMediaMountOnDevice(mount, device) {
			return false, &Error{Code: "import-media-device-in-use", Operation: "mount import media", Err: errors.New("selected volume already has a writable mount; unmount it before retrying")}
		}
		return false, nil
	})
}

func linuxImportMediaMountOnDevice(mount importMediaMountInfo, device ImportMediaDevice) bool {
	if mount.majorMinor == device.MajorMinor || mount.source == device.Path {
		return true
	}
	if mount.filesystem == "fuseblk" && strings.HasPrefix(mount.source, "/dev/") && path.Clean(mount.source) == mount.source {
		if info, err := os.Stat(mount.source); err == nil {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Mode&syscall.S_IFMT == syscall.S_IFBLK {
				return linuxImportMediaDeviceNumber(uint64(stat.Rdev)) == device.MajorMinor
			}
		}
	}
	return false
}

func attachLinuxImportMedia(ctx context.Context, spec importMediaMountSpec, source *os.File, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sourcePath := linuxImportMediaSourcePath(source)
	if spec.filesystem == "ntfs" {
		command := exec.CommandContext(ctx, "/sbin/mount.ntfs", spec.ntfsArguments(sourcePath, target)...)
		command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8"}
		return command.Run()
	}
	return syscall.Mount(sourcePath, target, spec.filesystem, linuxImportMediaMountFlags, spec.data)
}

func linuxImportMediaSourcePath(source *os.File) string {
	return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), source.Fd())
}

func openLinuxImportMediaVolume(spec importMediaMountSpec, device ImportMediaDevice, source *os.File, target string) (importMediaVolume, error) {
	root, err := openLinuxImportMediaAt(linuxImportMediaAtCWD, target, linuxImportMediaPathFD|syscall.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	mountID, err := linuxImportMediaMountID(root)
	if err == nil {
		var verified bool
		err = visitLinuxImportMediaMounts(func(mount importMediaMountInfo) (bool, error) {
			verified = matchesImportMediaMount(mount, spec, device, mountID, linuxImportMediaSourcePath(source), target)
			return verified, nil
		})
		if err == nil && !verified {
			err = errors.New("mount ID, source, filesystem or read-only options did not match")
		}
	}
	if err == nil {
		err = verifyLinuxImportMediaSource(source, device)
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return &linuxImportMediaVolume{root: root, mountID: mountID}, nil
}

func visitLinuxImportMediaMounts(visit func(importMediaMountInfo) (bool, error)) error {
	return visitLinuxImportMediaMountTable("/proc/thread-self/mountinfo", visit)
}

func visitLinuxImportMediaMountTable(table string, visit func(importMediaMountInfo) (bool, error)) error {
	file, err := os.Open(table)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		mount, err := parseImportMediaMountInfo(lines.Text())
		if err != nil {
			return err
		}
		if stop, err := visit(mount); stop || err != nil {
			return err
		}
	}
	return lines.Err()
}

func detachLinuxImportMedia(target string) error {
	err := syscall.Unmount(target, linuxImportMediaUmountFlags)
	if errors.Is(err, syscall.EBUSY) {
		err = syscall.Unmount(target, linuxImportMediaUmountFlags|syscall.MNT_DETACH)
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	return err
}

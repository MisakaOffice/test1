package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"syscall"
)

const linuxPortableWriteFlags = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC

func withPortableReadVolume(ctx context.Context, id string, use func(importMediaVolume) error) error {
	ops := linuxImportMediaMountOps()
	ops.resolve = resolvePortableMediaDevice
	var selected ImportMediaDevice
	var source *os.File
	ops.pin = func(device ImportMediaDevice) (*os.File, error) {
		file, err := pinLinuxPortableDevice(device, false)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
			return nil, errors.Join(portableDeviceBusy(err), file.Close())
		}
		selected, source = device, file
		return file, nil
	}
	return runImportMediaMount(ctx, id, "/run", ops, func(volume importMediaVolume) error {
		if err := verifyLinuxPortableDevice(source, selected); err != nil {
			return portableVolumeUnavailable(err)
		}
		if err := use(volume); err != nil {
			return err
		}
		return recheckPortableLinuxDevice(ctx, selected, source)
	})
}

func withPortableWriteVolume(ctx context.Context, id, name string, maxBytes int64, callback func(string) error) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	device, err := resolvePortableMediaDevice(ctx, id)
	if err != nil {
		return err
	}
	source, err := pinLinuxPortableDevice(device, false)
	if err != nil {
		return portableVolumeUnavailable(err)
	}
	defer source.Close()
	if err := syscall.Flock(int(source.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return portableDeviceBusy(err)
	}
	if err := requireLinuxPortableWritable(source); err != nil {
		return &Error{Code: "portable-media-read-only", Operation: "check portable write access", Err: err}
	}
	if err := checkPortableWriteMounts(device, ""); err != nil {
		return err
	}
	exclusive, err := pinLinuxPortableDevice(device, true)
	if err != nil {
		if errors.Is(err, syscall.EBUSY) {
			return portableDeviceBusy(err)
		}
		return portableVolumeUnavailable(err)
	}
	probeErr := checkPortableFilesystemBeforeMount(ctx, device.Filesystem, exclusive)
	if err := errors.Join(probeErr, exclusive.Close()); err != nil {
		return err
	}
	if device.Filesystem == "ntfs" {
		if err := probePortableNTFSWritable(ctx, source); err != nil {
			return err
		}
	}
	if err := recheckPortableLinuxDevice(ctx, device, source); err != nil {
		return err
	}
	if err := checkPortableWriteMounts(device, ""); err != nil {
		return err
	}
	target, err := os.MkdirTemp("/run", "cloudos-portable-media-")
	if err != nil {
		return err
	}
	var driver *portableNTFSDriver
	var attached bool
	defer func() {
		unmountErr := syscall.Unmount(target, linuxImportMediaUmountFlags)
		if !attached && (errors.Is(unmountErr, syscall.EINVAL) || errors.Is(unmountErr, syscall.ENOENT)) {
			unmountErr = nil
		}
		if driver != nil {
			retErr = errors.Join(retErr, driver.finish())
			if !attached {
				retry := syscall.Unmount(target, linuxImportMediaUmountFlags)
				if !errors.Is(retry, syscall.EINVAL) && !errors.Is(retry, syscall.ENOENT) {
					unmountErr = errors.Join(unmountErr, retry)
				}
			}
		}
		if unmountErr != nil {
			retErr = errors.Join(retErr, &Error{Code: "import-media-unmount-failed", Operation: "unmount portable media", Err: fmt.Errorf("移动卷未安全卸载，请勿直接拔出: %w", unmountErr)})
			return
		}
		retErr = errors.Join(retErr, os.Remove(target))
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if device.Filesystem == "ntfs" {
		driver, err = mountPortableNTFS(ctx, source, target)
	} else {
		var options string
		switch device.Filesystem {
		case "vfat":
			options = "utf8,uid=0,gid=0,umask=0077"
		case "exfat":
			options = "iocharset=utf8,uid=0,gid=0,umask=0077"
		}
		err = syscall.Mount(linuxImportMediaSourcePath(source), target, device.Filesystem, linuxPortableWriteFlags, options)
	}
	if err != nil {
		return &Error{Code: "portable-media-mount-failed", Operation: "mount portable media read-write", Err: err}
	}
	attached = true
	root, err := openLinuxImportMediaAt(linuxImportMediaAtCWD, target, linuxImportMediaReadFD|syscall.O_DIRECTORY|syscall.O_NOFOLLOW)
	if err != nil {
		return err
	}
	defer root.Close()
	mountID, err := linuxImportMediaMountID(root)
	if err != nil {
		return err
	}
	recheck := func() error {
		if err := recheckPortableLinuxDevice(ctx, device, source); err != nil {
			return err
		}
		if err := requireLinuxPortableWritable(source); err != nil {
			return err
		}
		if err := verifyPortableLinuxMount(device, mountID, linuxImportMediaSourcePath(source), target); err != nil {
			return &Error{Code: "portable-media-mount-unverified", Operation: "verify portable write mount", Err: err}
		}
		return checkPortableWriteMounts(device, mountID)
	}
	if err := recheck(); err != nil {
		return err
	}
	singleLimit := portableMaxBytes
	if device.Filesystem == "vfat" {
		singleLimit = portableFATLimit
	}
	return writePortableOutput(ctx, linuxImportMediaSourcePath(root), "/var/tmp", name, maxBytes, singleLimit, portablePartLimit, portableOutputOps{
		available: portableLinuxAvailable,
		publish:   publishPortableLinux,
		sync:      root.Sync,
		recheck:   recheck,
	}, callback)
}

func recheckPortableLinuxDevice(ctx context.Context, device ImportMediaDevice, source *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := resolvePortableMediaDevice(ctx, device.ID)
	if err != nil {
		return err
	}
	if current != device {
		return portableVolumeUnavailable(errors.New("selected volume identity changed"))
	}
	if err := verifyLinuxPortableDevice(source, device); err != nil {
		return portableVolumeUnavailable(err)
	}
	return ctx.Err()
}

func portableDeviceBusy(err error) error {
	return &Error{Code: "import-media-device-in-use", Operation: "lock or mount portable media", Err: fmt.Errorf("移动卷正在使用，请先卸载并关闭其他操作: %w", err)}
}

func checkPortableWriteMounts(device ImportMediaDevice, ownedID string) error {
	for _, table := range []string{"/proc/thread-self/mountinfo", "/proc/1/mountinfo"} {
		if err := visitLinuxImportMediaMountTable(table, func(mount importMediaMountInfo) (bool, error) {
			if mount.id != ownedID && linuxImportMediaMountOnDevice(mount, device) {
				return false, portableDeviceBusy(syscall.EBUSY)
			}
			return false, nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func verifyPortableLinuxMount(device ImportMediaDevice, mountID, source, target string) error {
	current, err := openLinuxImportMediaAt(linuxImportMediaAtCWD, target, linuxImportMediaPathFD|syscall.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer current.Close()
	currentID, err := linuxImportMediaMountID(current)
	if err != nil {
		return err
	}
	if currentID != mountID {
		return errors.New("portable media mount was detached or replaced")
	}
	verified := false
	err = visitLinuxImportMediaMounts(func(mount importMediaMountInfo) (bool, error) {
		verified = matchesPortableWriteMount(mount, device, mountID, source, target)
		return verified, nil
	})
	if err == nil && !verified {
		return errors.New("mount ID, source, filesystem or read-write options did not match")
	}
	return err
}

func matchesPortableWriteMount(mount importMediaMountInfo, device ImportMediaDevice, mountID, source, target string) bool {
	if mount.id != mountID || mount.target != target || mount.root != "/" || mount.source != source && mount.source != device.Path ||
		!hasImportMediaMountOption(mount.mountOptions, "rw") || !hasImportMediaMountOption(mount.superOptions, "rw") {
		return false
	}
	for _, option := range []string{"nosuid", "nodev", "noexec"} {
		if !hasImportMediaMountOption(mount.mountOptions, option) {
			return false
		}
	}
	if device.Filesystem == "ntfs" {
		return mount.filesystem == "fuseblk"
	}
	return mount.filesystem == device.Filesystem && mount.majorMinor == device.MajorMinor
}

func portableLinuxAvailable(dir string) (uint64, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(dir, &stats); err != nil {
		return 0, err
	}
	if stats.Frsize <= 0 {
		return 0, errors.New("invalid filesystem allocation unit")
	}
	unit := uint64(stats.Frsize)
	if uint64(stats.Bavail) > math.MaxUint64/unit {
		return math.MaxUint64, nil
	}
	return uint64(stats.Bavail) * unit, nil
}

func publishPortableLinux(source, destination string) error {
	err := publishImportMediaDirectory(source, destination)
	if errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return os.Link(source, destination)
	}
	return err
}

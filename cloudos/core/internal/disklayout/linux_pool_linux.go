package disklayout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
)

const linuxPoolDirectory = "cloudos-linux"
const linuxPoolSidecar = ".pool.json"

var ErrLinuxPoolUnregistered = errors.New("installed P3 has no dedicated Linux pool registration")

func privatePoolDir(root *os.Root, mount uint64) (*os.File, error) {
	parent, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	fd, err := syscall.Openat(int(parent.Fd()), linuxPoolDirectory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), linuxPoolDirectory)
	if actual, err := linuxFileMountID(file); err != nil || actual != mount {
		return nil, errors.Join(errors.New("Linux pool is not on the registered P3 mount"), err, file.Close())
	}
	info, err := file.Stat()
	if err != nil || info.Mode() != os.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Sys().(*syscall.Stat_t).Gid != 0 {
		return nil, errors.Join(errors.New("Linux pool must be a private root:root directory"), err, file.Close())
	}
	return file, nil
}

func createLinuxPool(root *os.Root, mount uint64, id LinuxPoolIdentity) error {
	if err := root.Mkdir(linuxPoolDirectory, 0700); err != nil {
		return fmt.Errorf("create new Linux pool (existing directories are not adopted): %w", err)
	}
	dir, err := privatePoolDir(root, mount)
	if err != nil {
		return err
	}
	defer dir.Close()
	pool, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := writeInstallFile(pool, linuxPoolSidecar, id.sidecar(), 0600); err != nil {
		return err
	}
	verified, err := openLinuxPool(root, mount, id)
	if err != nil {
		return err
	}
	return verified.Close()
}

func openLinuxPool(root *os.Root, mount uint64, id LinuxPoolIdentity) (*os.File, error) {
	dir, err := privatePoolDir(root, mount)
	if err != nil {
		return nil, err
	}
	fd, err := syscall.Openat(int(dir.Fd()), linuxPoolSidecar, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	file := os.NewFile(uintptr(fd), linuxPoolSidecar)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Mode() != 0600 {
		return nil, errors.Join(errors.New("invalid Linux pool sidecar type or permissions"), err, dir.Close())
	}
	stat := info.Sys().(*syscall.Stat_t)
	actual, err := linuxFileMountID(file)
	if err != nil || actual != mount || stat.Uid != 0 || stat.Gid != 0 || stat.Nlink != 1 {
		return nil, errors.Join(errors.New("untrusted Linux pool sidecar"), err, dir.Close())
	}
	if err := id.verifySidecar(file); err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	return dir, nil
}

// WithLinuxPool rechecks the dedicated P3 pool in an active WithInstalledPool
// callback. The read-only directory descriptor is borrowed only for use's duration.
// A successful return authenticates storage, not any instance or boot path.
func (pool InstalledPool) WithLinuxPool(ctx context.Context, use func(LinuxPoolIdentity, *os.File) error) error {
	if pool.linuxPool == nil || use == nil {
		return errors.New("Linux pool requires an active registered installation")
	}
	return pool.linuxPool(ctx, use)
}

func inspectLinuxPool(ctx context.Context, root *os.Root, mount uint64, installed Identity, disk blockDevice, sequence string, use func(LinuxPoolIdentity, *os.File) error) error {
	p3 := disk.Children[2]
	if !deviceName(p3.Name) {
		return errors.New("invalid registered P3 device")
	}
	volume, err := os.OpenFile("/dev/"+p3.Name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer volume.Close()
	check := func() (LinuxPoolIdentity, error) {
		if err := verifyExpansionDevice(volume, p3, disk.SectorBytes, sequence); err != nil {
			return LinuxPoolIdentity{}, err
		}
		if err := probePartitionSignatures(ctx, volume, "ext4"); err != nil {
			return LinuxPoolIdentity{}, err
		}
		table, err := linuxInspector().mountTable(ctx)
		if err != nil {
			return LinuxPoolIdentity{}, err
		}
		if err := verifyLinuxPoolMounts(table); err != nil {
			return LinuxPoolIdentity{}, err
		}
		return linuxPoolIdentity(installed, volume)
	}
	rootInfo, err := root.Lstat(linuxPoolDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return ErrLinuxPoolUnregistered
	}
	if err != nil || !rootInfo.IsDir() {
		return errors.Join(errors.New("invalid Linux pool directory"), err)
	}
	id, err := check()
	if err != nil {
		return err
	}
	if _, err := root.Lstat(linuxPoolDirectory + "/" + linuxPoolSidecar); errors.Is(err, os.ErrNotExist) {
		return ErrLinuxPoolUnregistered
	} else if err != nil {
		return err
	}
	dir, err := openLinuxPool(root, mount, id)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := use(id, dir); err != nil {
		return err
	}
	current, err := check()
	if err != nil || current != id {
		return errors.Join(errors.New("registered Linux pool changed"), err)
	}
	visible, err := openLinuxPool(root, mount, id)
	if err != nil {
		return err
	}
	defer visible.Close()
	before, err := dir.Stat()
	after, statErr := visible.Stat()
	if err != nil || statErr != nil || !os.SameFile(before, after) {
		return errors.Join(errors.New("Linux pool directory changed"), err, statErr)
	}
	return ctx.Err()
}

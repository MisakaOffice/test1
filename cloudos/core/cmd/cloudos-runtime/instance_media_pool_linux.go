package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func rootAtFD(file *os.File) (*os.Root, error) {
	return os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", file.Fd()))
}

func linuxMediaAvailableWithReserve(blocks, available, unit uint64, reserve int64) (int64, error) {
	if blocks == 0 || unit == 0 || available > blocks || blocks > math.MaxInt64/unit {
		return 0, errors.New("Linux 池返回了无效的容量")
	}
	return max(int64(0), int64(available*unit)-reserve), nil
}

func withLinuxPoolDir(id disklayout.LinuxPoolIdentity, dir *os.File, reserveBytes int64, cache *linuxstore.CachePool, use func(linuxMediaPool) error) error {
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("Linux 池正忙：%w", err)
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
	var stat syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &stat); err != nil {
		return err
	}
	unit := stat.Frsize
	if unit == 0 {
		unit = stat.Bsize
	}
	if stat.Type != 0xef53 || unit <= 0 {
		return errors.New("无效的 Linux ext4 存储池")
	}
	available, err := linuxMediaAvailableWithReserve(stat.Blocks, stat.Bavail, uint64(unit), reserveBytes)
	if err != nil {
		return err
	}
	root, err := rootAtFD(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	run, err := os.OpenRoot("/run")
	if err != nil {
		return err
	}
	defer run.Close()
	const name = "cloudos-linux-import-confirm"
	if err = run.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	parent, err := run.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	fd, err := syscall.Openat(int(parent.Fd()), name, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	ticketDir := os.NewFile(uintptr(fd), name)
	defer ticketDir.Close()
	info, err := ticketDir.Stat()
	if err != nil {
		return err
	}
	if info.Mode() != os.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("不安全的维护确认目录")
	}
	var runStat syscall.Statfs_t
	if err = syscall.Fstatfs(fd, &runStat); err != nil {
		return err
	}
	if runStat.Type != 0x01021994 {
		return errors.New("维护确认目录必须位于运行时内存盘")
	}
	tickets, err := rootAtFD(ticketDir)
	if err != nil {
		return err
	}
	defer tickets.Close()
	poolDir := fmt.Sprintf("/proc/self/fd/%d", dir.Fd())
	return use(linuxMediaPool{root: root, tickets: tickets, poolDir: poolDir, part: id.CloudPARTUUID, fsid: id.FSUUID, available: available, cache: cache})
}

func withInstalledLinuxMedia(ctx context.Context, write bool, use func(linuxMediaPool) error) error {
	if factorynative.FactoryLinuxPoolAvailable(ctx) {
		return factorynative.WithFactoryLinuxCacheSession(ctx, write, func(id disklayout.LinuxPoolIdentity, dir *os.File, reserve int64, cache *linuxstore.CachePool, _ string) error {
			return withLinuxPoolDir(id, dir, reserve, cache, use)
		})
	}
	return disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
		return installed.WithLinuxPool(ctx, func(id disklayout.LinuxPoolIdentity, dir *os.File) error {
			return withLinuxPoolDir(id, dir, 12<<30, nil, use)
		})
	})
}

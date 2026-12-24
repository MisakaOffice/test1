//go:build linux

package factorynative

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/datadisk"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

const p3ReserveBytes int64 = 12 << 30

func p3AvailableBytes(dir *os.File) (int64, error) {
	return p3AvailableBytesWithReserve(dir, p3ReserveBytes)
}

func p3AvailableBytesWithReserve(dir *os.File, reserve int64) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &st); err != nil {
		return 0, err
	}
	unit := uint64(st.Frsize)
	if unit == 0 {
		unit = uint64(st.Bsize)
	}
	if st.Type != 0xef53 || unit == 0 || st.Blocks == 0 || st.Bavail > st.Blocks || st.Blocks > math.MaxInt64/unit {
		return 0, errors.New("P3 文件系统容量无效")
	}
	free := int64(st.Bavail * unit)
	if free <= reserve {
		return 0, nil
	}
	return free - reserve, nil
}

func withPinnedP3(dir *os.File, use func(*os.Root, string) error) (result error) {
	fd := int(dir.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("Linux 池正忙：%w", err)
	}
	defer func() { result = errors.Join(result, syscall.Flock(fd, syscall.LOCK_UN)) }()
	path := fmt.Sprintf("/proc/self/fd/%d", fd)
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	return use(root, path)
}

type p3StoreUse func(id disklayout.LinuxPoolIdentity, root *os.Root, poolPath string, avail int64, cache *linuxstore.CachePool, winCachePoint string) error

func withLockedP3StoreWithCache(ctx context.Context, write bool, use p3StoreUse) error {
	return withP3Access(ctx, write, "", use)
}

func RecoverP3Instance(ctx context.Context, instanceID string) error {
	if !p3InstanceID.MatchString(instanceID) || instanceID == "00000000000000000000000000000000" {
		return errors.New("无效的 Linux 实例 ID")
	}
	return withP3Access(ctx, true, instanceID, nil)
}

func withP3Access(ctx context.Context, write bool, recoveryID string, use p3StoreUse) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	run := func(id disklayout.LinuxPoolIdentity, dir *os.File, reserve int64, cache *linuxstore.CachePool, winCachePoint string) error {
		return withPinnedP3(dir, func(root *os.Root, poolPath string) error {
			if err := checkP3PoolReceipts(root, id, cache); err != nil {
				return err
			}
			if recoveryID != "" {
				return linuxstore.RecoverInstanceWithCache(ctx, root, recoveryID, cache)
			}
			if err := prepareP3Pool(ctx, root, cache, write); err != nil {
				return err
			}
			avail, err := p3AvailableBytesWithReserve(dir, reserve)
			if err != nil {
				return err
			}
			return use(id, root, poolPath, avail, cache, winCachePoint)
		})
	}
	if !standaloneInstancePool() {
		return WithFactoryLinuxCacheSession(ctx, write, run)
	}
	lock, err := acquireLock(ctx)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lock.Close()) }()
	return disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
		return installed.WithLinuxPool(ctx, func(id disklayout.LinuxPoolIdentity, dir *os.File) error {
			return run(id, dir, p3ReserveBytes, nil, "")
		})
	})
}

func withLinuxLANPool(ctx context.Context, write bool, use func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error) error {
	return withLockedP3StoreWithCache(ctx, write, func(id disklayout.LinuxPoolIdentity, _ *os.Root, path string, available int64, cache *linuxstore.CachePool, cachePoint string) error {
		if write && (available <= 0 || cache != nil && (cache.Root == nil || cache.Available <= 0)) {
			return linuxstore.ErrInsufficientSpace
		}
		if write && cache != nil {
			volume, err := os.OpenRoot(cachePoint)
			if err != nil {
				return err
			}
			defer volume.Close()
			parent := volume
			for name := range strings.SplitSeq(cachelayout.Transfer, "/") {
				child, err := distributionChild(parent, name, true, checkDistributionDirectory)
				if err != nil {
					return err
				}
				defer child.Close()
				parent = child
			}
			cache.Transfer = parent
		}
		return use(id, path, available, cache)
	})
}

func factoryP3DataDiskStore(winCachePoint string) datadisk.Store {
	winDir := ""
	linuxDir := "/cloudos-userdata"
	reserve := factoryP3ReserveBytes
	if winCachePoint != "" {
		winDir = winCachePoint + "/" + userDataCacheName
		linuxDir = winCachePoint + "/" + userDataCacheName
		reserve = factoryWinCacheReserveBytes
	}
	return datadisk.Store{
		RegistryDir:    "/var/lib/cloudos-datadisks",
		LinuxDataDir:   linuxDir,
		WindowsDataDir: winDir,
		ReserveBytes:   reserve,
	}
}

func defaultDataDiskStore(installed disklayout.InstalledPool) datadisk.Store {
	controlPath := fmt.Sprintf("/proc/self/fd/%d", installed.Control.Fd())
	cachePath := fmt.Sprintf("/proc/self/fd/%d", installed.Cache.Fd())
	return datadisk.Store{
		RegistryDir:    controlPath + "/cloudos-datadisks",
		LinuxDataDir:   "/cloudos-userdata",
		WindowsDataDir: cachePath + "/" + userDataCacheName,
		ReserveBytes:   p3ReserveBytes,
	}
}

func InspectP3Layers(ctx context.Context, instanceID string) (linuxstore.LayerState, error) {
	var state linuxstore.LayerState
	err := withLockedP3StoreWithCache(ctx, false, func(_ disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, cache *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		var err error
		state, err = linuxstore.InspectLayersWithCache(ctx, root, instanceID, cache)
		return err
	})
	return state, err
}

func RenameP3Instance(ctx context.Context, instanceID, name string) (systemcatalog.System, error) {
	var out systemcatalog.System
	err := withLockedP3StoreWithCache(ctx, true, func(id disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, _ *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		row, err := linuxstore.Rename(root, instanceID, name)
		if err != nil {
			return err
		}
		out, err = linuxInventoryRow(id, row)
		return err
	})
	return out, err
}

func SelectP3Slot(ctx context.Context, instanceID, slot string) (systemcatalog.System, error) {
	var out systemcatalog.System
	err := withLockedP3StoreWithCache(ctx, true, func(id disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, _ *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		row, err := linuxstore.SelectSlot(root, instanceID, slot)
		if err != nil {
			return err
		}
		out, err = linuxInventoryRow(id, row)
		return err
	})
	return out, err
}

func ManageP3Draft(ctx context.Context, instanceID, action string) (systemcatalog.System, error) {
	var out systemcatalog.System
	err := withLockedP3StoreWithCache(ctx, true, func(id disklayout.LinuxPoolIdentity, root *os.Root, poolPath string, avail int64, cache *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		var row linuxstore.Row
		var err error
		switch action {
		case "begin":
			row, err = linuxstore.BeginDraftWithCache(ctx, root, instanceID, cache)
		case "discard":
			row, err = linuxstore.DiscardDraftWithCache(root, instanceID, cache)
		case "publish":
			row, err = linuxstore.PublishDraftWithCache(ctx, root, poolPath, instanceID, linuxstore.LoopExt4Merger{}, avail, cache)
		default:
			return errors.New("不支持的 Linux 草稿操作")
		}
		if err != nil {
			return err
		}
		out, err = linuxInventoryRow(id, row)
		return err
	})
	return out, err
}

func SwitchP3Mode(ctx context.Context, instanceID, mode, action string) (systemcatalog.System, error) {
	var out systemcatalog.System
	err := withLockedP3StoreWithCache(ctx, true, func(id disklayout.LinuxPoolIdentity, root *os.Root, poolPath string, avail int64, cache *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		row, err := linuxstore.SwitchModeWithCache(ctx, root, poolPath, instanceID, mode, action, linuxstore.LoopExt4Merger{}, avail, cache)
		if err != nil {
			return err
		}
		out, err = linuxInventoryRow(id, row)
		return err
	})
	return out, err
}

func DeleteP3Instance(ctx context.Context, instanceID string) error {
	err := withLockedP3StoreWithCache(ctx, true, func(_ disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, cache *linuxstore.CachePool, _ string) error {
		return deleteP3InstanceGuarded(
			func() error { return verifyP3Receipt(root, instanceID) },
			func() error { return clearDefaultBootForInstanceLocked(ctx, instanceID, "linux") },
			func() error { return linuxstore.DeleteWithCache(root, instanceID, cache) },
		)
	})
	if err != nil {
		return err
	}
	return ReleasePersonalDataDiskBindings(ctx, instanceID)
}

func RecoverP3Pool(ctx context.Context) error {
	return withLockedP3StoreWithCache(ctx, true, func(_ disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, cache *linuxstore.CachePool, _ string) error {
		return ctx.Err()
	})
}

func ExportP3Bundle(ctx context.Context, instanceID string, out io.Writer) (linuxbundle.Info, error) {
	var info linuxbundle.Info
	err := withLockedP3StoreWithCache(ctx, false, func(_ disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, cache *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		var err error
		info, err = linuxstore.ExportWithCache(ctx, root, instanceID, linuxbundle.QCOW2, out, cache)
		return err
	})
	return info, err
}

func ApplyP3Incremental(ctx context.Context, instanceID string, src io.ReaderAt, size int64, approvedHex string) (systemcatalog.System, error) {
	raw, err := hex.DecodeString(approvedHex)
	if err != nil || len(raw) != 32 {
		return systemcatalog.System{}, errors.New("无效的增量更新确认摘要")
	}
	var approved [32]byte
	copy(approved[:], raw)
	var out systemcatalog.System
	err = withLockedP3StoreWithCache(ctx, true, func(id disklayout.LinuxPoolIdentity, root *os.Root, poolPath string, avail int64, cache *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		row, err := linuxstore.ApplyIncrementalWithCache(ctx, root, poolPath, instanceID, src, size, approved, avail, cache)
		if err != nil {
			return err
		}
		out, err = linuxInventoryRow(id, row)
		return err
	})
	return out, err
}

func ReleasePersonalDataDiskBindings(ctx context.Context, instanceID string) error {
	if hasFactoryProfile() {
		return factoryP3DataDiskStore("/").ReleaseInstanceBindings(instanceID)
	}
	return disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
		return defaultDataDiskStore(installed).ReleaseInstanceBindings(instanceID)
	})
}

func ListPersonalDataDisks(ctx context.Context) ([]datadisk.Disk, error) {
	if hasFactoryProfile() {
		registered, err := loadProfile()
		if err != nil {
			return nil, err
		}
		if err := checkMachine(registered); err != nil {
			return nil, err
		}
		if _, statErr := os.Lstat("/var/lib/cloudos-datadisks"); errors.Is(statErr, os.ErrNotExist) {
			return []datadisk.Disk{}, nil
		}
		var list []datadisk.Disk
		_, err = withPortableCatalog(ctx, registered.systemID, func(session portableSession) (bool, error) {
			return true, mountFactoryLinuxWinCache(ctx, session, false, func(point string) error {
				if _, cErr := checkManagedCacheDirectory(point, userDataCacheName, false); cErr != nil {
					return cErr
				}
				var lErr error
				list, lErr = factoryP3DataDiskStore(point).List()
				return lErr
			})
		})
		return list, err
	}
	var list []datadisk.Disk
	err := disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
		var err error
		list, err = defaultDataDiskStore(installed).List()
		return err
	})
	return list, err
}

func CreatePersonalDataDisk(ctx context.Context, name, osType string, capacityBytes int64) (datadisk.Disk, error) {
	if hasFactoryProfile() {
		registered, err := loadProfile()
		if err != nil {
			return datadisk.Disk{}, err
		}
		var created datadisk.Disk
		_, err = withPortableCatalog(ctx, registered.systemID, func(session portableSession) (bool, error) {
			return true, session.store.mount(ctx, true, false, func(mount versionMount) error {
				if _, cErr := checkManagedCacheDirectory(mount.point, userDataCacheName, true); cErr != nil {
					return cErr
				}
				var st syscall.Statfs_t
				if err := syscall.Statfs(mount.point, &st); err != nil {
					return err
				}
				unit := uint64(st.Frsize)
				if unit == 0 {
					unit = uint64(st.Bsize)
				}
				avail := int64(st.Bavail * unit)
				var cErr error
				created, cErr = factoryP3DataDiskStore(mount.point).Create(ctx, name, osType, capacityBytes, avail)
				return cErr
			})
		})
		return created, err
	}
	lock, err := acquireLock(ctx)
	if err != nil {
		return datadisk.Disk{}, err
	}
	defer lock.Close()
	var created datadisk.Disk
	err = disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
		targetFd := installed.Control
		if osType == "windows" {
			targetFd = installed.Cache
		}
		var st syscall.Statfs_t
		if err := syscall.Fstatfs(int(targetFd.Fd()), &st); err != nil {
			return err
		}
		unit := uint64(st.Frsize)
		if unit == 0 {
			unit = uint64(st.Bsize)
		}
		avail := int64(st.Bavail * unit)
		var err error
		created, err = defaultDataDiskStore(installed).Create(ctx, name, osType, capacityBytes, avail)
		return err
	})
	return created, err
}

func BindPersonalDataDisk(ctx context.Context, diskID, instanceID, osType, source string, bind bool) (datadisk.Disk, error) {
	if hasFactoryProfile() && source == "linux-p3" {
		if osType != "linux" {
			return datadisk.Disk{}, datadisk.ErrCrossOSShare
		}
		var updated datadisk.Disk
		err := withLockedP3StoreWithCache(ctx, false, func(_ disklayout.LinuxPoolIdentity, root *os.Root, _ string, _ int64, _ *linuxstore.CachePool, winCachePoint string) error {
			if _, cErr := checkManagedCacheDirectory(winCachePoint, userDataCacheName, false); cErr != nil {
				return cErr
			}
			dd := factoryP3DataDiskStore(winCachePoint)
			syncFn := func(bound string) error {
				_, sErr := linuxstore.SetDataDisk(root, instanceID, bound)
				return sErr
			}
			var bErr error
			if bind {
				updated, bErr = dd.Bind(diskID, instanceID, osType, syncFn)
			} else {
				updated, bErr = dd.Unbind(diskID, instanceID, syncFn)
			}
			return bErr
		})
		return updated, err
	}
	if hasFactoryProfile() {
		if osType != "windows" {
			return datadisk.Disk{}, datadisk.ErrCrossOSShare
		}
		var updated datadisk.Disk
		err := withInstancePoolSession(ctx, true, nil, func(cat systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
			if session == nil {
				return errors.New("未找到 Windows 实例存储会话")
			}
			return session.store.mount(ctx, true, false, func(mount versionMount) error {
				if _, cErr := checkManagedCacheDirectory(mount.point, userDataCacheName, false); cErr != nil {
					return cErr
				}
				dd := factoryP3DataDiskStore(mount.point)
				syncFn := func(bound string) error {
					return cat.SetDataDisk(instanceID, bound)
				}
				var bErr error
				if bind {
					updated, bErr = dd.Bind(diskID, instanceID, osType, syncFn)
				} else {
					updated, bErr = dd.Unbind(diskID, instanceID, syncFn)
				}
				return bErr
			})
		})
		return updated, err
	}
	lock, err := acquireLock(ctx)
	if err != nil {
		return datadisk.Disk{}, err
	}
	defer lock.Close()
	var updated datadisk.Disk
	err = disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
		dd := defaultDataDiskStore(installed)
		var syncFn func(string) error
		if source == "linux-p3" {
			if osType != "linux" {
				return datadisk.ErrCrossOSShare
			}
			syncFn = func(bound string) error {
				return installed.WithLinuxPool(ctx, func(_ disklayout.LinuxPoolIdentity, dir *os.File) error {
					root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
					if err != nil {
						return err
					}
					defer root.Close()
					_, err = linuxstore.SetDataDisk(root, instanceID, bound)
					return err
				})
			}
		} else {
			if osType != "windows" {
				return datadisk.ErrCrossOSShare
			}
			syncFn = func(bound string) error {
				return WithInstancePool(ctx, true, nil, func(cat systemcatalog.Catalog, _ InstancePreparation, _ string) error {
					return cat.SetDataDisk(instanceID, bound)
				})
			}
		}
		var err error
		if bind {
			updated, err = dd.Bind(diskID, instanceID, osType, syncFn)
		} else {
			updated, err = dd.Unbind(diskID, instanceID, syncFn)
		}
		return err
	})
	return updated, err
}

package factorynative

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/guestool/internal/imagebundle"
	"clouddesktop/guestool/internal/systemcatalog"
)

const instancePoolName = "CloudOS-Instances"

func instanceDirectoryDescriptor() []byte {
	descriptor := firstInstallDescriptor()
	acl := descriptor[le.Uint32(descriptor[16:]):]
	length := 8 + int(le.Uint16(acl[10:]))
	le.PutUint16(acl[2:], uint16(length))
	le.PutUint16(acl[4:], 1)
	return descriptor[:len(descriptor)-len(acl)+length]
}

func checkInstancePoolDirectory(point string, create bool) error {
	path := filepath.Join(point, instancePoolName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return nil
		}
		if err := os.Mkdir(path, 0700); err != nil {
			return err
		}
		if err := syscall.Setxattr(path, "system.ntfs_acl", instanceDirectoryDescriptor(), 0); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !info.IsDir() {
		return errors.New("映像存储位置不是受管目录")
	}
	if err := noAlternateType(point, instancePoolName, true); err != nil {
		return err
	}
	acl, err := versionDescriptor(path)
	if err != nil || !bytes.Equal(acl, instanceDirectoryDescriptor()) {
		return errors.Join(errors.New("映像目录不具备专属保护权限；未更改此目录"), err)
	}
	return nil
}

func InstanceInventory(ctx context.Context) (systemcatalog.Snapshot, error) {
	if standaloneInstancePool() {
		var inventory systemcatalog.Snapshot
		err := withStandaloneInstancePool(ctx, false, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string) error {
			var err error
			inventory, err = catalog.Inventory()
			return err
		})
		return inventory, err
	}
	profile, err := loadProfile()
	if err != nil {
		return systemcatalog.Snapshot{}, err
	}
	return (systemcatalog.Catalog{Dir: instanceControlDir(profile.disk.String())}).Inventory()
}

func InstancePoolVolumeCapacity(ctx context.Context) (total, free uint64, err error) {
	profile, err := loadProfile()
	if err != nil {
		return 0, 0, err
	}
	_, err = withPortableCatalog(ctx, profile.systemID, func(session portableSession) (bool, error) {
		return true, session.store.mount(ctx, false, false, func(mount versionMount) error {
			var stat syscall.Statfs_t
			if err := syscall.Statfs(mount.point, &stat); err != nil {
				return err
			}
			unit := stat.Frsize
			if unit == 0 {
				unit = stat.Bsize
			}
			if unit <= 0 || stat.Blocks == 0 || stat.Bavail > stat.Blocks || stat.Blocks > ^uint64(0)/uint64(unit) {
				return errors.New("NTFS 容量数据无效")
			}
			total, free = stat.Blocks*uint64(unit), stat.Bavail*uint64(unit)
			return nil
		})
	})
	return
}

func instanceControlDir(diskID string) string {
	return filepath.Join("/var/lib", "cloudos-imported-"+diskID)
}

func WithInstancePool(ctx context.Context, write bool, manifest *imagebundle.Manifest, use func(systemcatalog.Catalog, InstancePreparation, string) error) error {
	if manifest != nil {
		if err := validateInstanceManifest(*manifest); err != nil {
			return err
		}
	}
	if standaloneInstancePool() {
		return withStandaloneInstancePool(ctx, write, manifest, use)
	}
	profile, err := loadProfile()
	if err != nil {
		return err
	}
	_, err = withPortableCatalog(ctx, profile.systemID, func(session portableSession) (bool, error) {
		if write && (session.catalog.Draft != nil || session.store.state.next != nil) {
			return false, errors.New("请先完成映像更新或待启动操作")
		}
		var prepare InstancePreparation
		var bootNote string
		if manifest != nil {
			err := session.store.host.withVerifiedBCD(ctx, session.store.state, func(template []byte) error {
				target := InstanceBCDTarget{DiskGUID: profile.disk, ESPPartUUID: profile.esp, CachePartUUID: profile.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
				if _, err := PrepareInstanceBCD(template, target); err != nil {
					bootNote = "此机的启动配置不适合作为独立冷启动模板；只保存系统映像。"
					return nil
				}
				prepare = func(poolID, instanceID, dir string) ([]systemcatalog.Artifact, error) {
					instance := target
					instance.PoolID, instance.InstanceID = poolID, instanceID
					return writeInstanceAssets(ctx, dir, *manifest, instance, template)
				}
				bootNote = "将生成独立启动配置和差分盘；尚未启用固件交接。"
				return nil
			})
			if err != nil {
				return false, err
			}
		}
		return true, session.store.mount(ctx, write, true, func(mount versionMount) error {
			if manifest != nil {
				if err := mount.checkSpace(instanceManifestBytes(*manifest)); err != nil {
					return err
				}
			}
			path := filepath.Join(mount.point, instancePoolName)
			if err := checkInstancePoolDirectory(mount.point, write && manifest != nil); err != nil {
				return err
			}
			control := instanceControlDir(profile.disk.String())
			return use(systemcatalog.Catalog{Dir: control, BackingDir: path}, prepare, bootNote)
		})
	})
	return err
}

func instanceManifestBytes(manifest imagebundle.Manifest) uint64 {
	size := uint64(manifest.V0.Size)
	if manifest.V1 != nil {
		size += uint64(manifest.V1.Size)
	}
	return size
}

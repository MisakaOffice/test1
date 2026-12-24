package factorynative

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func instanceDirectoryDescriptor() []byte {
	descriptor := firstInstallDescriptor()
	acl := descriptor[le.Uint32(descriptor[16:]):]
	length := 8 + int(le.Uint16(acl[10:]))
	le.PutUint16(acl[2:], uint16(length))
	le.PutUint16(acl[4:], 1)
	return descriptor[:len(descriptor)-len(acl)+length]
}

func checkInstancePoolDirectory(name string, dir *os.Root, fresh bool) error {
	if name == cachelayout.Systems || name == systemcatalog.WindowsPools {
		return checkLinuxCacheACL(dir, fresh, true)
	}
	return checkDistributionDirectory(dir, fresh)
}

func InstanceInventory(ctx context.Context) (systemcatalog.Snapshot, error) {
	if standaloneInstancePool() {
		return standaloneListing(ctx, systemcatalog.Catalog.Inventory)
	}
	profile, err := loadProfile()
	if err != nil {
		return systemcatalog.Snapshot{}, err
	}
	var snapshot systemcatalog.Snapshot
	_, err = withNativeLock(ctx, profile, func() (struct{}, error) {
		var readErr error
		snapshot, readErr = (systemcatalog.Catalog{Dir: instanceControlDir(profile.disk.String())}).Inventory()
		if readErr == nil {
			snapshot, readErr = appendFactoryP3Inventory(ctx, snapshot)
		}
		return struct{}{}, readErr
	})
	if err != nil {
		return systemcatalog.Snapshot{}, err
	}
	return snapshot, nil
}

func standaloneListing(ctx context.Context, list func(systemcatalog.Catalog) (systemcatalog.Snapshot, error)) (systemcatalog.Snapshot, error) {
	var snapshot systemcatalog.Snapshot
	err := withStandaloneCatalog(ctx, false, nil, func(catalog systemcatalog.Catalog, pool disklayout.InstalledPool) error {
		windows, err := list(catalog)
		if err != nil {
			return err
		}
		snapshot, err = appendP3Inventory(ctx, pool, windows)
		return err
	})
	if err != nil {
		return systemcatalog.Snapshot{}, err
	}
	return snapshot, nil
}

func ListInstances(ctx context.Context) (snapshot systemcatalog.Snapshot, err error) {
	if standaloneInstancePool() {
		return standaloneListing(ctx, systemcatalog.Catalog.List)
	}
	err = WithInstancePool(ctx, false, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string) error {
		snapshot, err = catalog.List()
		if err == nil {
			snapshot, err = appendFactoryP3Inventory(ctx, snapshot)
		}
		return err
	})
	if err != nil {
		return systemcatalog.Snapshot{}, err
	}
	return snapshot, nil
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
	return withInstancePoolSession(ctx, write, manifest, func(catalog systemcatalog.Catalog, prepare InstancePreparation, note string, _ *portableSession) error {
		return use(catalog, prepare, note)
	})
}

func InspectInstance(ctx context.Context, id string) (systemcatalog.System, error) {
	if standaloneInstancePool() {
		return inspectStandaloneInstance(ctx, id)
	}
	var row systemcatalog.System
	err := withInstancePoolSession(ctx, false, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
		var err error
		row, err = catalog.Inspect(id)
		if err == nil && row.OSType == "linux" {
			addLinuxInspection(&row, session == nil || session.store.state.disk.installed)
			return ctx.Err()
		}
		if err != nil || row.BootState != "handoff-unverified" {
			return err
		}
		if session == nil {
			row.BootReason = "本机未绑定该实例的 Windows 原生引导配置。"
			return nil
		}
		var invalid error
		var firmwareErr error
		err = catalog.WithBootFiles(id, func(poolID string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			registered := session.store.host.registered
			target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: poolID, InstanceID: id}
			invalid = verifyInstanceBootFiles(target, instance, files)
			if invalid == nil {
				_, firmwareErr = inspectInstanceBootEntry(linuxEFI{}, session.store.state.disk.table.parts[0], target)
				if firmwareErr == nil {
					firmwareErr = verifyInstanceESP(ctx, session.store.state, target, instance)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if invalid != nil {
			row.BootState, row.BootReason = "boot-assets-invalid", "启动预检查未通过："+invalid.Error()
		} else if firmwareErr != nil {
			row.BootState, row.BootReason = "firmware-unavailable", "实例引导文件已核对。"+firmwareErr.Error()
			if errors.Is(firmwareErr, errInstanceBootEntryMissing) && session.store.state.disk.installed && session.catalog.Draft == nil {
				row.BootState = "deployment-needed"
			}
		} else {
			row.BootState = "firmware-registered"
			row.BootReason = "已核对本实例的启动项、ESP 引导文件和所选还原点；尚未启用桌面启动交接。"
		}
		return ctx.Err()
	})
	return row, err
}

func withInstancePoolSession(ctx context.Context, write bool, manifest *imagebundle.Manifest, use func(systemcatalog.Catalog, InstancePreparation, string, *portableSession) error) error {
	if manifest != nil {
		if err := validateInstanceManifest(*manifest); err != nil {
			return err
		}
	}
	if standaloneInstancePool() {
		return withStandaloneInstancePool(ctx, write, manifest, func(catalog systemcatalog.Catalog, prepare InstancePreparation, note string) error {
			return use(catalog, prepare, note, nil)
		})
	}
	profile, err := loadProfile()
	if err != nil {
		return err
	}
	_, err = withPortableCatalog(ctx, profile.systemID, func(session portableSession) (bool, error) {
		if session.store.host.registered != profile {
			return false, errors.New("磁盘登记已改变，请重新检查实例存储")
		}
		if write && (session.catalog.Draft != nil || session.store.state.next != nil) {
			return false, errors.New("请先完成映像更新或待启动操作")
		}
		var prepare InstancePreparation
		var bootNote string
		if manifest != nil {
			err := session.store.host.withVerifiedBCD(ctx, session.store.state, func(factory []byte) error {
				target := InstanceBCDTarget{DiskGUID: profile.disk, ESPPartUUID: profile.esp, CachePartUUID: profile.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
				template, err := selectInstanceBCDTemplate(factory, target, readProvisionedInstanceBCD)
				if err != nil {
					bootNote = "没有可用的独立冷启动模板；只保存系统映像。" + err.Error()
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
			control := instanceControlDir(profile.disk.String())
			return use(systemcatalog.Catalog{Dir: control, BackingDir: mount.point, CheckCacheDir: checkInstancePoolDirectory}, prepare, bootNote, &session)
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

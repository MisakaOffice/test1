//go:build linux

package factorynative

import (
	"context"
	"errors"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func ReconcileWindowsInstanceReturn(ctx context.Context, instanceID string) (bool, error) {
	reconciled := false
	err := withInstancePoolSession(ctx, true, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
		if session != nil && !session.store.state.disk.installed {
			return nil
		}
		var err error
		reconciled, err = reconcileConsumedWindowsReturn(ctx, catalog, instanceID)
		return err
	})
	return reconciled, err
}

func reconcileConsumedWindowsReturn(ctx context.Context, catalog systemcatalog.Catalog, filter string) (bool, error) {
	if _, err := (linuxEFI{}).read("BootNext"); !errors.Is(err, os.ErrNotExist) {
		return false, errors.New("一次性 UEFI BootNext 尚未消费，不能提前结清启动回执")
	}
	done, err := reconcileWindowsReturn(ctx, catalog, filter)
	if err != nil || done {
		return done, err
	}
	return reconcileDefaultWindowsReturn(ctx, catalog, filter)
}

func windowsDeploymentVerifier(ctx context.Context, session *portableSession) windowsDeploymentCheck {
	return func(poolID string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		registered := session.store.host.registered
		target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: poolID, InstanceID: instance.InstanceID}
		if err := verifyInstanceBootFiles(target, instance, files); err != nil {
			return "", err
		}
		found, err := checkInstanceEFIStore(linuxEFI{}, session.store.state, target)
		if err != nil {
			return "", err
		}
		if found.entry.name == "" {
			return "", errInstanceBootEntryMissing
		}
		return found.entry.name, verifyInstanceESP(ctx, session.store.state, target, instance)
	}
}

func withWindowsOperation(ctx context.Context, use func(systemcatalog.Catalog, profile, windowsDeploymentCheck) error) error {
	if standaloneInstancePool() {
		return withStandaloneCatalog(ctx, true, nil, func(catalog systemcatalog.Catalog, pool disklayout.InstalledPool) error {
			if _, err := reconcileConsumedWindowsReturn(ctx, catalog, ""); err != nil {
				return err
			}
			open := func(callback func(profile, windowsDeploymentCheck) error) error {
				return withStandaloneWindows(ctx, pool, false, func(boot standaloneWindows) error {
					return callback(boot.registered, boot.verify)
				})
			}
			return withReleasedWindowsVerifier(open, func(registered profile, verify windowsDeploymentCheck) error {
				return use(catalog, registered, verify)
			})
		})
	}
	return withInstancePoolSession(ctx, true, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
		if session == nil || !session.store.state.disk.installed {
			return errors.New("需要已登记的安装版 CloudOS")
		}
		if _, err := reconcileConsumedWindowsReturn(ctx, catalog, ""); err != nil {
			return err
		}
		return use(catalog, session.store.host.registered, windowsDeploymentVerifier(ctx, session))
	})
}

func SelectWindowsInstanceMode(ctx context.Context, id, mode string) error {
	return withWindowsOperation(ctx, func(catalog systemcatalog.Catalog, _ profile, verify windowsDeploymentCheck) error {
		return applyWindowsInstanceChange(
			mode == "restore",
			func() error { return ClearDefaultBootForInstanceLocked(ctx, id, "windows") },
			func() error { return selectWindowsMode(ctx, catalog, id, mode, verify) },
		)
	})
}

func ResolveWindowsInstanceMode(ctx context.Context, request systemcatalog.WindowsResolution) (systemcatalog.Instance, error) {
	var result systemcatalog.Instance
	err := withWindowsOperation(ctx, func(catalog systemcatalog.Catalog, registered profile, verify windowsDeploymentCheck) error {
		if err := ClearDefaultBootForInstanceLocked(ctx, request.InstanceID, "windows"); err != nil {
			return err
		}
		space := func(required uint64) error {
			free, err := fastbootCapacity(catalog.BackingDir)
			if err != nil {
				return err
			}
			if free < required || free-required < 2*maxTemplate {
				return errors.New("WINCACHE 空间不足，无法安全创建还原点和空白工作盘")
			}
			return nil
		}
		clean := func(image *diskImage) error {
			_, identity, err := windowsVolume(image.parent)
			if err != nil {
				return err
			}
			part, err := certifyVersionVolume(image, identity)
			if err != nil {
				return err
			}
			volume := io.NewSectionReader(image, int64(part.first*image.sector), int64(part.count*image.sector))
			return withReadOnlyNBD(ctx, volume, image.sector, func(device string) error {
				if _, err := checkNTFSDevice(ctx, registered, device, ntfsIdentity{}, logMaxBytes); err != nil {
					return errors.Join(errors.New("Windows 系统盘未通过离线检查，已保留改动，请完整关闭 Windows 后再合并"), err)
				}
				return checkVersionWindowsPending(ctx, device)
			})
		}
		var err error
		result, err = resolveWindowsMode(ctx, catalog, request, verify, space, clean)
		return err
	})
	return result, err
}

func CheckWindowsInstanceStart(ctx context.Context, id string) (string, error) {
	var mode string
	err := withWindowsOperation(ctx, func(catalog systemcatalog.Catalog, _ profile, verify windowsDeploymentCheck) error {
		return catalog.WithBootFiles(id, func(poolID string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			mode = instance.WindowsMode()
			_, err := verify(poolID, instance, files)
			return err
		})
	})
	return mode, err
}

func ArmWindowsInstanceStart(ctx context.Context, id, mode string, available, claim func() error) error {
	return armInstance(ctx, id, mode, available, claim, nil)
}

func AwaitWindowsRestore(ctx context.Context, id string, available, claim, selectBoot func() error) error {
	return AwaitWindowsBoot(ctx, id, "restore", available, claim, selectBoot)
}

func AwaitWindowsBoot(ctx context.Context, id, mode string, available, claim, selectBoot func() error) error {
	if selectBoot == nil {
		return errors.New("缺少启动选择器")
	}
	return armInstance(ctx, id, mode, available, claim, selectBoot)
}

func armInstance(ctx context.Context, id, mode string, available, claim, selectBoot func() error) error {
	if mode != "restore" && mode != "persist" {
		return errors.New("请选择还原或不还原启动模式")
	}
	if available == nil || claim == nil {
		return errors.New("缺少本次开机的一次性启动守卫")
	}
	if err := available(); err != nil {
		return err
	}
	if !p3InstanceID.MatchString(id) {
		return errors.New("Windows 实例启动需要已登记的硬盘安装版 CloudOS")
	}
	if standaloneInstancePool() {
		return armStandaloneWindows(ctx, id, mode, available, claim, selectBoot)
	}
	registered, err := loadProfile()
	if err != nil {
		return err
	}
	_, err = withPortableCatalog(ctx, registered.systemID, func(session portableSession) (bool, error) {
		store := session.store
		if store.host.registered != registered || !store.state.disk.installed || session.catalog.Draft != nil || store.state.next != nil {
			return false, errors.New("请核对安装盘并完成待处理的启动或更新")
		}
		makeCatalog := func(point string) systemcatalog.Catalog {
			return systemcatalog.Catalog{Dir: instanceControlDir(registered.disk.String()), BackingDir: point, CheckCacheDir: checkInstancePoolDirectory}
		}
		if selectBoot != nil {
			if err := store.mount(ctx, true, true, func(mount versionMount) error {
				_, err := reconcileConsumedWindowsReturn(ctx, makeCatalog(mount.point), "")
				return err
			}); err != nil {
				return false, err
			}
		}
		var target InstanceBCDTarget
		var record PendingWindowsInstanceBoot
		err := store.mount(ctx, selectBoot == nil, true, func(mount versionMount) error {
			catalog := makeCatalog(mount.point)
			var capacity func() (uint64, error)
			if selectBoot == nil {
				if _, err := reconcileConsumedWindowsReturn(ctx, catalog, ""); err != nil {
					return err
				}
			} else {
				capacity = func() (uint64, error) { return fastbootCapacity(mount.point) }
			}
			if err := available(); err != nil {
				return err
			}
			verify := func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
				target = InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: pool, InstanceID: id}
				return windowsDeploymentVerifier(ctx, &session)(pool, instance, files)
			}
			var err error
			record, err = prepareInstanceBoot(ctx, catalog, id, mode, verify, capacity, selectBoot)
			return err
		})
		if err != nil {
			return false, err
		}
		if err := store.host.recheck(ctx, store.state); err != nil {
			return false, err
		}
		if err := claim(); err != nil {
			return false, err
		}
		return true, scheduleInstanceEFIStore(ctx, linuxEFI{}, store.state, target, record.FirmwareEntry)
	})
	return err
}

func SelectWindowsInstanceSlot(ctx context.Context, id, slot string) error {
	if slot != "V0" && slot != "V1" {
		return errors.New("默认还原点必须是 V0 或 V1")
	}
	return withWindowsOperation(ctx, func(catalog systemcatalog.Catalog, _ profile, verify windowsDeploymentCheck) error {
		return selectWindowsSlot(ctx, catalog, id, slot, verify)
	})
}

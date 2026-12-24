package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

type standaloneWindows struct {
	state      identity
	registered profile
	esp        *os.Root
	manager    []byte
	template   []byte
}

func standaloneAssets() ([]byte, []byte, error) {
	if instanceManagerHash == "" {
		return nil, nil, errors.New("请使用包含已验证 bootmgfw.efi 和冷启动 BCD 的 CloudOS 安装介质")
	}
	manager, err := readLocalDistributionFile("/etc/tci/instance-boot/bootmgfw.efi", instanceBCDMax)
	if err != nil {
		return nil, nil, err
	}
	if err := verifyStandaloneManager(manager, instanceManagerHash); err != nil {
		return nil, nil, err
	}
	cold, err := readProvisionedInstanceBCD()
	return manager, cold, err
}

func StandaloneWindowsAvailable() bool {
	manager, cold, err := standaloneAssets()
	return err == nil && len(manager) > 0 && validColdBCD(cold)
}

func (boot standaloneWindows) target(pool, id string) InstanceBCDTarget {
	return InstanceBCDTarget{boot.registered.disk, boot.registered.esp, boot.registered.cache, pool, id}
}

func (boot standaloneWindows) source(*os.Root) ([]byte, error) {
	return boot.manager, nil
}

func (boot standaloneWindows) checkSpace() error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(boot.esp.Name(), &stat); err != nil {
		return err
	}
	if stat.Bsize <= 0 || stat.Bavail > stat.Blocks || stat.Bavail < uint64(len(boot.manager)+len(boot.template)+2*mib)/uint64(stat.Bsize)+1 {
		return errors.New("EFI 系统分区空间不足，无法部署独立引导")
	}
	return nil
}

func withStandaloneWindows(ctx context.Context, pool disklayout.InstalledPool, write bool, use func(standaloneWindows) error) error {
	if err := requireNoBlankIntent(); err != nil {
		return err
	}
	manager, cold, err := standaloneAssets()
	if err != nil {
		return err
	}
	return pool.WithWindowsESP(ctx, write, func(root *os.Root, disk io.ReaderAt, size, sector uint64) error {
		table, err := readGPT(disk, size, sector)
		if err != nil {
			return err
		}
		registered, err := standaloneProfile(pool.Identity, table)
		if err != nil {
			return err
		}
		template, err := localizePinnedInstanceBCD(cold, registered)
		if err != nil {
			return err
		}
		firmware, err := inspectFirmwareMode(linuxEFI{}, table.parts[0], false)
		if err != nil || firmware.next != nil || firmware.cloud.name == "" || firmware.cloud.num != le.Uint16(firmware.current) {
			return errors.Join(errors.New("需要 CloudOS 作为当前和默认启动项，且无待处理的一次性启动"), err)
		}
		state := identity{standalone: true, disk: diskTarget{table: table, installed: true, sector: sector}, firmware: firmware, windowsBoot: firmware.windows.num}
		return use(standaloneWindows{state: state, registered: registered, esp: root, manager: manager, template: template})
	})
}

func (boot standaloneWindows) verify(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
	target := boot.target(pool, instance.InstanceID)
	if err := verifyInstanceBootFiles(target, instance, files); err != nil {
		return "", err
	}
	found, err := checkInstanceEFIStore(linuxEFI{}, boot.state, target)
	if err != nil {
		return "", err
	}
	if found.entry.name == "" || !instance.BootDeploymentReserved {
		return "", errInstanceBootEntryMissing
	}
	return found.entry.name, verifyInstanceWithManager(boot.esp, target, instance, boot.source)
}

func inspectStandaloneInstance(ctx context.Context, id string) (systemcatalog.System, error) {
	var row systemcatalog.System
	err := withStandaloneCatalog(ctx, false, nil, func(catalog systemcatalog.Catalog, pool disklayout.InstalledPool) error {
		var err error
		row, err = catalog.Inspect(id)
		if err != nil {
			return err
		}
		if row.OSType == "linux" {
			addLinuxInspection(&row, true)
		} else if row.BootState == "handoff-unverified" {
			err = withStandaloneWindows(ctx, pool, false, func(boot standaloneWindows) error {
				return catalog.WithBootFiles(id, func(poolID string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
					_, err := boot.verify(poolID, instance, files)
					return err
				})
			})
			switch {
			case errors.Is(err, errInstanceBootEntryMissing):
				row.BootState, row.BootReason = "deployment-needed", "请在编辑菜单部署独立引导。"
			case err != nil:
				row.BootState, row.BootReason = "firmware-unavailable", err.Error()
			default:
				row.BootState, row.BootReason = "firmware-registered", "已核对独立启动项、引导文件和还原点。"
			}
		}
		return ctx.Err()
	})
	return row, err
}

func deployStandaloneInstance(ctx context.Context, id string) (InstanceDeployment, error) {
	var receipt InstanceDeployment
	err := withStandaloneCatalog(ctx, true, nil, func(catalog systemcatalog.Catalog, pool disklayout.InstalledPool) error {
		return withStandaloneWindows(ctx, pool, true, func(boot standaloneWindows) error {
			return catalog.WithBootDeployment(id, func(poolID string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File, protect func() error) error {
				target := boot.target(poolID, id)
				if err := verifyInstanceBootFiles(target, instance, files); err != nil {
					return err
				}
				bcd, err := fileBound(files[systemcatalog.RoleBootConfig], instanceBCDMax)
				if err != nil {
					return err
				}
				if err := VerifyInstanceBCDCopy(boot.template, bcd, target); err != nil {
					return err
				}
				preflight := func() error {
					if !instance.BootDeploymentReserved {
						if err := boot.checkSpace(); err != nil {
							return err
						}
					}
					return preflightInstanceEFI(boot.state, target)
				}
				entry, err := installInstanceBoot(ctx, preflight, protect, func() error {
					return deployInstanceWithManager(ctx, boot.esp, target, instance, bcd, boot.source)
				}, func() error {
					return verifyInstanceWithManager(boot.esp, target, instance, boot.source)
				}, func() (bootEntry, error) { return registerInstanceEFI(ctx, boot.state, target) })
				if err != nil {
					return err
				}
				receipt = InstanceDeployment{SchemaVersion: 1, InstanceID: id, FirmwareEntry: entry.name, Status: "registered"}
				return nil
			})
		})
	})
	if err != nil {
		return InstanceDeployment{}, err
	}
	return receipt, nil
}

func armStandaloneWindows(ctx context.Context, id, mode string, available, claim, selectBoot func() error) error {
	return withStandaloneCatalog(ctx, true, nil, func(catalog systemcatalog.Catalog, pool disklayout.InstalledPool) error {
		if _, err := reconcileConsumedWindowsReturn(ctx, catalog, ""); err != nil {
			return err
		}
		var state identity
		var target InstanceBCDTarget
		var record PendingWindowsInstanceBoot
		err := withStandaloneWindows(ctx, pool, false, func(boot standaloneWindows) error {
			state = boot.state
			capacity := func() (uint64, error) { return fastbootCapacity(catalog.BackingDir) }
			verify := func(poolID string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
				if err := available(); err != nil {
					return "", err
				}
				target = boot.target(poolID, id)
				if selectBoot == nil {
					free, err := capacity()
					if err != nil {
						return "", err
					}
					if _, _, err := bootSpace(files[systemcatalog.RoleActive], free); err != nil {
						return "", err
					}
				}
				return boot.verify(poolID, instance, files)
			}
			var err error
			if selectBoot == nil {
				record, err = prepareInstanceBoot(ctx, catalog, id, mode, verify, nil, nil)
			} else {
				record, err = prepareInstanceBoot(ctx, catalog, id, mode, verify, capacity, selectBoot)
			}
			return err
		})
		if err != nil {
			return err
		}
		if err := claim(); err != nil {
			return err
		}
		return scheduleInstanceEFIStore(ctx, linuxEFI{}, state, target, record.FirmwareEntry)
	})
}

func standalonePreparation(ctx context.Context, pool disklayout.InstalledPool) (profile, []byte, error) {
	var registered profile
	var template []byte
	err := withStandaloneWindows(ctx, pool, false, func(boot standaloneWindows) error {
		if err := boot.checkSpace(); err != nil {
			return err
		}
		registered, template = boot.registered, boot.template
		_, err := PrepareInstanceBCD(template, boot.target(strings.Repeat("a", 32), strings.Repeat("b", 32)))
		return err
	})
	if err != nil {
		return profile{}, nil, fmt.Errorf("无法准备独立引导：%w", err)
	}
	return registered, template, nil
}

package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/defaultboot"
	"clouddesktop/cloudos/core/internal/disklayout"
)

type CacheRepairReceipt struct {
	InstanceID    string `json:"instanceId"`
	FirmwareEntry string `json:"firmwareEntry"`
	Status        string `json:"status"`
}

// StandaloneCacheRepairAvailable reports an installed standalone pool whose
// P4 fell back to a read-only NTFS mount after an unclean Windows shutdown.
func StandaloneCacheRepairAvailable(ctx context.Context) bool {
	if !standaloneInstancePool() {
		return false
	}
	return disklayout.WithReadOnlyCachePool(ctx, func(disklayout.InstalledPool) error { return nil }) == nil
}

// RepairStandaloneCache boots the Windows instance that was running when the
// machine lost power once, so Windows replays the WINCACHE NTFS journal. Only
// the signed pending-boot receipt selects the instance and its firmware entry.
func RepairStandaloneCache(ctx context.Context, claim func() error) (CacheRepairReceipt, error) {
	var receipt CacheRepairReceipt
	if !standaloneInstancePool() || claim == nil {
		return receipt, errors.New("需要硬盘安装版 CloudOS 的独立系统存储")
	}
	lock, err := acquireLock(ctx)
	if err != nil {
		return receipt, err
	}
	defer lock.Close()
	err = disklayout.WithReadOnlyCachePool(ctx, func(pool disklayout.InstalledPool) error {
		catalog := standaloneCatalog(pool)
		pending, err := catalog.PendingWindowsBoot()
		if err != nil {
			return err
		}
		var cfg defaultboot.Config
		configured := false
		if pending == nil {
			if cfg, configured, err = readDefaultWindowsBoot(ctx, pool); err != nil {
				return err
			}
		}
		target, ok, err := standaloneCacheRepairTarget(pending, cfg, configured, catalog)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("没有找到上次启动的 Windows 记录，且未设置可自动修复的 Windows 默认启动。请通过 UEFI 启动菜单启动上次使用的 Windows 并正常关机，或把硬盘接到 Windows 电脑运行 chkdsk 修复 WINCACHE 分区")
		}
		var state identity
		var bcdTarget InstanceBCDTarget
		var entry string
		err = withStandaloneWindows(ctx, pool, false, func(boot standaloneWindows) error {
			state, bcdTarget = boot.state, boot.target(target.PoolID, target.InstanceID)
			selection, err := checkInstanceEFIStore(linuxEFI{}, boot.state, bcdTarget)
			if err != nil {
				return err
			}
			if target.FirmwareEntry != "" && selection.entry.name != target.FirmwareEntry {
				return fmt.Errorf("上次启动的 UEFI 启动项 %s 已不存在或已改变，请重新部署独立引导", target.FirmwareEntry)
			}
			entry = selection.entry.name
			return nil
		})
		if err != nil {
			return err
		}
		if err := writeRepairIntent(linuxEFI{}, target.InstanceID); err != nil {
			return err
		}
		if err := claim(); err != nil {
			return errors.Join(err, clearRepairIntent(linuxEFI{}))
		}
		if err := scheduleInstanceEFIStore(ctx, linuxEFI{}, state, bcdTarget, entry); err != nil {
			return errors.Join(err, clearRepairIntent(linuxEFI{}))
		}
		receipt = CacheRepairReceipt{InstanceID: target.InstanceID, FirmwareEntry: entry, Status: "repair-scheduled"}
		return nil
	})
	return receipt, err
}

func readDefaultWindowsBoot(ctx context.Context, pool disklayout.InstalledPool) (defaultboot.Config, bool, error) {
	var cfg defaultboot.Config
	var configured bool
	err := pool.WithWindowsESP(ctx, false, func(root *os.Root, _ io.ReaderAt, _, _ uint64) error {
		var readErr error
		cfg, configured, readErr = readDefaultBootConfig(root)
		return readErr
	})
	return cfg, configured, err
}

// clearConsumedRepairIntent removes a repair intent left behind when the
// booted Windows image has no CloudOS guest repair service.
func clearConsumedRepairIntent() error {
	if _, err := (linuxEFI{}).read("BootNext"); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return clearRepairIntent(linuxEFI{})
}

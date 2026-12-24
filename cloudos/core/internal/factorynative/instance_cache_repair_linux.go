package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"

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
	lock, err := acquireLock()
	if err != nil {
		return receipt, err
	}
	defer lock.Close()
	err = disklayout.WithReadOnlyCachePool(ctx, func(pool disklayout.InstalledPool) error {
		pending, err := standaloneCatalog(pool).PendingWindowsBoot()
		if err != nil {
			return err
		}
		if pending == nil || pending.PoolID == "" || !windowsBootEntry.MatchString(pending.FirmwareEntry) {
			return errors.New("没有找到上次启动的 Windows 记录，无法自动修复。请把硬盘接到 Windows 电脑运行 chkdsk 修复 WINCACHE 分区")
		}
		var state identity
		var target InstanceBCDTarget
		err = withStandaloneWindows(ctx, pool, false, func(boot standaloneWindows) error {
			state, target = boot.state, boot.target(pending.PoolID, pending.InstanceID)
			selection, err := checkInstanceEFIStore(linuxEFI{}, boot.state, target)
			if err != nil {
				return err
			}
			if selection.entry.name != pending.FirmwareEntry {
				return fmt.Errorf("上次启动的 UEFI 启动项 %s 已不存在或已改变，请重新部署独立引导", pending.FirmwareEntry)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := writeRepairIntent(linuxEFI{}, pending.InstanceID); err != nil {
			return err
		}
		if err := claim(); err != nil {
			return errors.Join(err, clearRepairIntent(linuxEFI{}))
		}
		if err := scheduleInstanceEFIStore(ctx, linuxEFI{}, state, target, pending.FirmwareEntry); err != nil {
			return errors.Join(err, clearRepairIntent(linuxEFI{}))
		}
		receipt = CacheRepairReceipt{InstanceID: pending.InstanceID, FirmwareEntry: pending.FirmwareEntry, Status: "repair-scheduled"}
		return nil
	})
	return receipt, err
}

// clearConsumedRepairIntent removes a repair intent left behind when the
// booted Windows image has no CloudOS guest repair service.
func clearConsumedRepairIntent() error {
	if _, err := (linuxEFI{}).read("BootNext"); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return clearRepairIntent(linuxEFI{})
}

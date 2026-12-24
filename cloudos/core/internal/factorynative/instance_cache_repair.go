package factorynative

import (
	"errors"

	"clouddesktop/cloudos/core/internal/defaultboot"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

type cacheRepairTarget struct {
	InstanceID    string
	PoolID        string
	FirmwareEntry string
}

func usablePendingWindowsBoot(pending *systemcatalog.WindowsBootReceipt) bool {
	return pending != nil && pending.PoolID != "" && windowsBootEntry.MatchString(pending.FirmwareEntry)
}

// standaloneCacheRepairTarget prefers the signed pending-boot receipt. When a
// Windows system was started directly by the UEFI default-boot selector, no
// pending activity exists, so the configured default Windows instance is the
// only reliable record of what must be booted to replay the NTFS journal.
func standaloneCacheRepairTarget(pending *systemcatalog.WindowsBootReceipt, cfg defaultboot.Config, configured bool, catalog systemcatalog.Catalog) (cacheRepairTarget, bool, error) {
	if pending != nil {
		if !usablePendingWindowsBoot(pending) {
			return cacheRepairTarget{}, false, errors.New("上次启动的 Windows 记录不完整，请重新启动一次该系统后再修复")
		}
		return cacheRepairTarget{InstanceID: pending.InstanceID, PoolID: pending.PoolID, FirmwareEntry: pending.FirmwareEntry}, true, nil
	}
	if !configured || cfg.Kind != defaultboot.KindWindows || cfg.Mode != defaultboot.ModePersist {
		return cacheRepairTarget{}, false, nil
	}
	row, err := catalog.Inspect(cfg.InstanceID)
	if err != nil {
		if errors.Is(err, systemcatalog.ErrNotFound) {
			return cacheRepairTarget{}, false, nil
		}
		return cacheRepairTarget{}, false, err
	}
	if row.OSType != "windows" || !row.BootDeploymentReserved || row.WindowsMode() != "persist" {
		return cacheRepairTarget{}, false, nil
	}
	return cacheRepairTarget{InstanceID: cfg.InstanceID, PoolID: cfg.PoolID}, true, nil
}

package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxstore"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func withP3Inventory(ctx context.Context, installed disklayout.InstalledPool, use func(disklayout.LinuxPoolIdentity, *os.Root) error) error {
	return installed.WithLinuxPool(ctx, func(id disklayout.LinuxPoolIdentity, dir *os.File) error {
		root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
		if err != nil {
			return err
		}
		defer root.Close()
		return use(id, root)
	})
}

func checkP3PoolReceipts(root *os.Root, id disklayout.LinuxPoolIdentity, cache *linuxstore.CachePool) error {
	rows, err := linuxstore.List(root)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := verifyP3Receipt(root, row.InstanceID); err != nil {
			return err
		}
		if _, err := linuxInventoryRow(id, row); err != nil {
			return err
		}
		if row.CachePARTUUID != "" && (cache == nil || cache.Root == nil || cache.PARTUUID != row.CachePARTUUID) {
			return errors.New("Linux 实例的 WINCACHE 存储池与登记不符")
		}
		if row.HasPendingTx {
			info, err := root.Lstat(row.InstanceID + "/tx.json")
			if err != nil || !rootOwned(info, false) {
				return errors.New("Linux 事务日志不属于受保护的实例")
			}
		}
	}
	return nil
}

func verifyP3Receipt(root *os.Root, instanceID string) error {
	if !p3InstanceID.MatchString(instanceID) {
		return errors.New("无效的 Linux 实例 ID")
	}
	for _, name := range []string{instanceID, instanceID + "/instance.json"} {
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != 0 || stat.Gid != 0 || (name == instanceID && info.Mode() != os.ModeDir|0700) || (name != instanceID && (info.Mode() != 0600 || stat.Nlink != 1)) {
			return errors.New("Linux 发布回执不属于受保护的 root 私有实例")
		}
	}
	return nil
}

func readP3Rows(id disklayout.LinuxPoolIdentity, root *os.Root) ([]systemcatalog.System, error) {
	var rows []systemcatalog.System
	children, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	for _, child := range children {
		if p3InstanceID.MatchString(child.Name()) {
			if err := verifyP3Receipt(root, child.Name()); err != nil {
				return nil, err
			}
		}
	}
	entries, err := linuxstore.List(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if err := verifyP3Receipt(root, entry.InstanceID); err != nil {
			return nil, err
		}
		row, err := linuxInventoryRow(id, entry)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func appendP3Inventory(ctx context.Context, pool disklayout.InstalledPool, snapshot systemcatalog.Snapshot) (systemcatalog.Snapshot, error) {
	var rows []systemcatalog.System
	err := withP3Inventory(ctx, pool, func(id disklayout.LinuxPoolIdentity, root *os.Root) error {
		var rErr error
		rows, rErr = readP3Rows(id, root)
		return rErr
	})
	if errors.Is(err, disklayout.ErrLinuxPoolUnregistered) {
		return snapshot, nil
	}
	if err != nil {
		return systemcatalog.Snapshot{}, fmt.Errorf("不能核对 P3 Linux 库存：%w", err)
	}
	snapshot.Systems = append(snapshot.Systems, rows...)
	return snapshot, nil
}

func appendFactoryP3Inventory(ctx context.Context, snapshot systemcatalog.Snapshot) (systemcatalog.Snapshot, error) {
	if !FactoryLinuxPoolAvailable(ctx) {
		return snapshot, nil
	}
	var rows []systemcatalog.System
	err := WithFactoryLinuxPool(ctx, func(id disklayout.LinuxPoolIdentity, dir *os.File, _ int64) error {
		root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
		if err != nil {
			return err
		}
		defer root.Close()
		rows, err = readP3Rows(id, root)
		return err
	})
	if err != nil {
		return systemcatalog.Snapshot{}, fmt.Errorf("不能核对 P3 Linux 库存：%w", err)
	}
	snapshot.Systems = append(snapshot.Systems, rows...)
	return snapshot, nil
}

func InspectP3Instance(ctx context.Context, instanceID string) (systemcatalog.System, error) {
	var row systemcatalog.System
	err := withAnyP3Inventory(ctx, func(id disklayout.LinuxPoolIdentity, root *os.Root) error {
		if err := verifyP3Receipt(root, instanceID); err != nil {
			return err
		}
		entry, err := linuxstore.Get(root, instanceID)
		if err != nil {
			return err
		}
		if err := verifyP3Receipt(root, entry.InstanceID); err != nil {
			return err
		}
		row, err = linuxInventoryRow(id, entry)
		if err != nil {
			return err
		}
		row.LinuxInspection = linuxInventoryDetails(id, entry)
		return nil
	})
	if err != nil {
		return systemcatalog.System{}, err
	}
	return row, nil
}

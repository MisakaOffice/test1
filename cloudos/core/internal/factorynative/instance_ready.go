package factorynative

import (
	"context"
	"errors"
	"os"

	"clouddesktop/cloudos/core/internal/fastboot"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func prepareInstanceBoot(ctx context.Context, catalog systemcatalog.Catalog, id, mode string, verify windowsDeploymentCheck, capacity func() (uint64, error), selectBoot func() error) (PendingWindowsInstanceBoot, error) {
	var record PendingWindowsInstanceBoot
	if mode != "restore" && mode != "persist" || verify == nil || (capacity == nil) != (selectBoot == nil) {
		return record, errors.New("无效的 Windows 启动准备请求")
	}
	if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
		return record, errors.Join(systemcatalog.ErrBusy, err)
	}
	token, err := catalog.BeginWindowsBoot(ctx, id, "", func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		if mode != instance.WindowsMode() {
			return "", errors.New("Windows 启动模式已变化，请重新检查后启动")
		}
		check := func() (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			active := files[systemcatalog.RoleActive]
			if mode == "restore" {
				if err := requireEmptyWindowsLeaf(active); err != nil {
					return "", err
				}
			}
			if capacity != nil {
				if instance.DataDiskID != "" {
					return "", errors.New("已绑定个人盘，请使用常规启动")
				}
				free, err := capacity()
				if err != nil {
					return "", err
				}
				if _, _, err := bootSpace(active, free); err != nil {
					return "", err
				}
			}
			return verify(pool, instance, files)
		}
		entry, err := check()
		if err != nil {
			return "", err
		}
		if !windowsBootEntry.MatchString(entry) {
			return "", errInstanceBootEntryMissing
		}
		if selectBoot != nil {
			if err := selectBoot(); err != nil {
				return "", err
			}
			again, err := check()
			if err != nil || again != entry {
				return "", errors.Join(err, errors.New("预备的启动环境已改变"))
			}
		}
		record = PendingWindowsInstanceBoot{SchemaVersion: 1, InstanceID: id, FirmwareEntry: entry, Mode: mode}
		return entry, ctx.Err()
	})
	if err != nil {
		return PendingWindowsInstanceBoot{}, err
	}
	record.Token = token
	return record, nil
}

func bootSpace(active *os.File, free uint64) (uint64, fastboot.SpaceReport, error) {
	stat, err := active.Stat()
	if err != nil {
		return 0, fastboot.SpaceReport{}, err
	}
	info, err := readEnvelope(active, stat.Size())
	if err != nil {
		return 0, fastboot.SpaceReport{}, err
	}
	budget, err := fastboot.CheckSpace(fastboot.SpaceInput{Free: free, Disks: []fastboot.DiskSpace{{Virtual: info.VirtualDiskSize}}})
	return info.VirtualDiskSize, budget, err
}

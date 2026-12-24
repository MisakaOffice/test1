package disklayout

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func InstalledStorageCapacity(ctx context.Context) (InstalledCapacity, error) {
	var result InstalledCapacity
	probe := linuxInspector()
	mounts, err := probe.mountTable(ctx)
	if err != nil {
		return result, err
	}
	var root mountEntry
	for _, entry := range mounts {
		if entry.Target == "/" {
			if root.ID != 0 || entry.ID == 0 {
				return result, errors.New("ambiguous root")
			}
			root = entry
		}
	}
	if root.Filesystem != "ext4" || root.Root != "/" {
		return result, errors.New("not an installed CloudOS root")
	}
	visible, err := linuxMountID("/")
	if err != nil || visible != root.ID {
		return result, errors.New("root mount changed")
	}
	devices, err := probe.blockDevices(ctx)
	if err != nil {
		return result, err
	}
	for _, disk := range devices {
		if len(disk.Children) != 4 || !disk.localWritableDisk() || !deviceName(disk.Name) {
			continue
		}
		ids := Identity{DiskGUID: disk.TableGUID}
		var system blockDevice
		for _, part := range disk.Children {
			switch strings.ToLower(part.PartType) {
			case espType:
				ids.ESPPARTUUID = part.PartGUID
			case cloudType:
				ids.CloudPARTUUID = part.PartGUID
				system = part
			case cacheType:
				ids.CachePARTUUID = part.PartGUID
			}
		}
		if system.Number != root.Number {
			continue
		}
		matched, err := matchInstalledDisk(devices, ids, probe.block)
		if err != nil {
			return result, err
		}
		if matched.Number != disk.Number || matched.Children[2].Number != root.Number {
			return result, errors.New("GPT 匹配结果不属于当前 CloudOS 根分区")
		}
		file, err := os.OpenFile(filepath.Join("/dev", disk.Name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return result, err
		}
		defer file.Close()
		seq, err := linuxLocalDiskSequence(disk.Number)
		if err != nil {
			return result, err
		}
		if err = verifyExpansionDevice(file, matched, disk.SectorBytes, seq); err != nil {
			return result, err
		}
		layout, err := readExpansionGPT(file, disk.SizeBytes, disk.SectorBytes, ids)
		if err != nil {
			return result, err
		}
		if err = matchExpansionGeometry(matched, layout); err != nil {
			return result, err
		}
		plan, err := planExpansion(layout, ExpandRequest{UseAll: true})
		if err != nil {
			return result, err
		}
		result = InstalledCapacity{
			TargetDisk: file.Name(), CurrentPartitionBytes: plan.CurrentPartitionBytes,
			ExpandableBytes: plan.ExpandableBytes, LayoutSystemReserveBytes: plan.LayoutSystemReserveBytes,
			ApplyBlockedReason: "尚未验证受控离线真盘写入及中断恢复，不会修改 GPT 或 NTFS。",
		}
		cache, err := installedCapacityCacheMount(mounts, nativeMounts.Cache, matched.Children[3].Number, probe.sourceDevice)
		if err != nil {
			return InstalledCapacity{}, err
		}
		if cache.ID != 0 {
			dir, err := os.OpenFile(nativeMounts.Cache, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
			if err != nil {
				return InstalledCapacity{}, err
			}
			defer dir.Close()
			mid, err := linuxFileMountID(dir)
			if err != nil || mid != cache.ID {
				return InstalledCapacity{}, errors.New("cache mount changed")
			}
			var stat syscall.Statfs_t
			if err = syscall.Fstatfs(int(dir.Fd()), &stat); err != nil {
				return InstalledCapacity{}, err
			}
			blockSize := stat.Frsize
			if blockSize == 0 {
				blockSize = stat.Bsize
			}
			if blockSize <= 0 {
				return InstalledCapacity{}, errors.New("NTFS 返回无效的文件系统分配单位")
			}
			total, free, err := installedCapacityVolume(stat.Blocks, stat.Bavail, uint64(blockSize), result.CurrentPartitionBytes)
			if err != nil {
				return InstalledCapacity{}, err
			}
			result.CurrentVolumeBytes = &total
			result.VolumeFreeBytes = &free
		}
		return result, ctx.Err()
	}
	return result, errors.New("未找到与当前 CloudOS 根分区匹配的四分区磁盘")
}

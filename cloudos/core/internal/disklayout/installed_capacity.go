package disklayout

import (
	"errors"
	"math/bits"
)

type InstalledCapacity struct {
	TargetDisk               string  `json:"targetDisk"`
	CurrentPartitionBytes    uint64  `json:"currentPartitionBytes"`
	CurrentVolumeBytes       *uint64 `json:"currentVolumeBytes"`
	VolumeFreeBytes          *uint64 `json:"volumeFreeBytes"`
	LayoutSystemReserveBytes uint64  `json:"layoutSystemReserveBytes"`
	ExpandableBytes          uint64  `json:"expandableBytes"`
	ApplySupported           bool    `json:"applySupported"`
	ApplyBlockedReason       string  `json:"applyBlockedReason"`
}

func installedCapacityCacheMount(mounts []mountEntry, target, partition string, sourceDevice func(string) (string, error)) (mountEntry, error) {
	var cache mountEntry
	for _, entry := range mounts {
		if entry.Target != target {
			continue
		}
		if cache.ID != 0 || entry.ID == 0 || entry.Root != "/" {
			return mountEntry{}, errors.New("无法确认唯一的完整 WINCACHE 卷挂载")
		}
		switch entry.Filesystem {
		case "ntfs3":
			if entry.Number != partition {
				return mountEntry{}, errors.New("WINCACHE 挂载不属于已验证的 P4 分区")
			}
		case "fuseblk":
			number, err := sourceDevice(entry.Source)
			if err != nil || number != partition {
				return mountEntry{}, errors.New("无法确认 WINCACHE 的 NTFS 挂载来源为已验证的 P4 分区")
			}
		default:
			return mountEntry{}, errors.New("WINCACHE 路径已挂载其他或不受支持的文件系统")
		}
		cache = entry
	}
	return cache, nil
}

func installedCapacityVolume(blocks, available, blockSize, partitionBytes uint64) (total, free uint64, err error) {
	upper, volumeBytes := bits.Mul64(blocks, blockSize)
	if upper != 0 || volumeBytes == 0 || volumeBytes > partitionBytes || available > blocks {
		return 0, 0, errors.New("NTFS 卷容量与 P4 分区边界不一致")
	}
	return volumeBytes, available * blockSize, nil
}

package disklayout

import (
	"fmt"
	"math"
)

const (
	mib = 1 << 20
	gib = 1 << 30

	partitionAlignment = mib
	espSize            = 512 * mib
	msrSize            = 16 * mib
	cloudRootReserve   = 12 * gib
	cacheSystemReserve = (36 + 36 + 16) * gib

	espType   = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	msrType   = "e3c9e316-0b5c-4db8-817d-f92df00215ae"
	cloudType = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	cacheType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
)

type Partition struct {
	Number      int    `json:"number"`
	Role        string `json:"role"`
	TypeGUID    string `json:"typeGuid"`
	Filesystem  string `json:"filesystem"`
	OffsetBytes uint64 `json:"offsetBytes"`
	SizeBytes   uint64 `json:"sizeBytes"`
}

type Plan struct {
	TotalBytes              uint64       `json:"totalBytes"`
	AlignmentBytes          uint64       `json:"alignmentBytes"`
	Partitions              [4]Partition `json:"partitions"`
	CloudRootReserveBytes   uint64       `json:"cloudRootReserveBytes"`
	CloudRepositoryBytes    uint64       `json:"cloudRepositoryBytes"`
	CacheSystemReserveBytes uint64       `json:"cacheSystemReserveBytes"`
	CacheSharedBytes        uint64       `json:"cacheSharedBytes"`
}

func Preview(totalBytes uint64, cloudGiB uint64) (Plan, error) {
	return PreviewWithSectorSize(totalBytes, cloudGiB, 512)
}

func PreviewWithTail(totalBytes, cloudGiB, sectorBytes, reserveGiB uint64) (Plan, error) {
	plan, err := PreviewWithSectorSize(totalBytes, cloudGiB, sectorBytes)
	if err != nil {
		return Plan{}, err
	}
	if reserveGiB > plan.CacheSharedBytes/gib {
		return Plan{}, fmt.Errorf("reserving %d GiB at the disk tail would consume WINCACHE system headroom", reserveGiB)
	}
	plan.Partitions[3].SizeBytes -= reserveGiB * gib
	plan.CacheSharedBytes -= reserveGiB * gib
	return plan, nil
}

func PreviewWithSectorSize(totalBytes, cloudGiB, sectorBytes uint64) (Plan, error) {
	if !validSectorSize(sectorBytes) || totalBytes == 0 || totalBytes%sectorBytes != 0 {
		return Plan{}, fmt.Errorf("invalid disk geometry: %d bytes with %d-byte logical sectors", totalBytes, sectorBytes)
	}
	if cloudGiB < cloudRootReserve/gib || cloudGiB > math.MaxUint64/gib {
		return Plan{}, fmt.Errorf("invalid CloudOS size %d GiB: at least %d GiB is reserved for the system", cloudGiB, cloudRootReserve/gib)
	}
	cloudBytes := cloudGiB * gib
	const cloudOffset = partitionAlignment + espSize + msrSize
	const fixedBytes = cloudOffset + partitionAlignment + cacheSystemReserve
	alignedBytes := totalBytes - totalBytes%partitionAlignment
	if alignedBytes < fixedBytes || cloudBytes > alignedBytes-fixedBytes {
		return Plan{}, fmt.Errorf("disk cannot fit %d GiB for CloudOS and %d GiB for the cache system reserve", cloudGiB, cacheSystemReserve/gib)
	}
	cacheOffset := cloudOffset + cloudBytes
	cacheBytes := alignedBytes - partitionAlignment - cacheOffset
	return Plan{
		TotalBytes:     totalBytes,
		AlignmentBytes: partitionAlignment,
		Partitions: [4]Partition{
			{1, "esp", espType, "vfat", partitionAlignment, espSize},
			{2, "msr", msrType, "", partitionAlignment + espSize, msrSize},
			{3, "cloudos", cloudType, "ext4", cloudOffset, cloudBytes},
			{4, "wincache", cacheType, "ntfs", cacheOffset, cacheBytes},
		},
		CloudRootReserveBytes:   cloudRootReserve,
		CloudRepositoryBytes:    cloudBytes - cloudRootReserve,
		CacheSystemReserveBytes: cacheSystemReserve,
		CacheSharedBytes:        cacheBytes - cacheSystemReserve,
	}, nil
}

func validSectorSize(sectorBytes uint64) bool {
	return sectorBytes == 512 || sectorBytes == 4096
}

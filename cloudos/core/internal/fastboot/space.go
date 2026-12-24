package fastboot

import (
	"errors"
	"fmt"
	"math/bits"
)

type SpaceInput struct {
	Free, PageGrowth, Safety, Temporary, OtherGrowth uint64
	Disks                                            []DiskSpace
}

type DiskSpace struct {
	Virtual, Reusable uint64
}

type SpaceReport struct {
	Required, Shortfall uint64
}

func CheckSpace(input SpaceInput) (SpaceReport, error) {
	if len(input.Disks) == 0 {
		return SpaceReport{}, errors.New("space budget requires at least one disk")
	}

	reserve, carry := bits.Add64(input.PageGrowth, input.Safety, 0)
	if carry != 0 {
		return SpaceReport{}, errors.New("space reserve overflow")
	}
	reserve = max(16<<30, reserve)
	temporary := max(64<<20, input.Temporary)
	required, carry := bits.Add64(reserve, temporary, 0)
	if carry != 0 {
		return SpaceReport{}, errors.New("temporary space budget overflow")
	}
	required, carry = bits.Add64(required, input.OtherGrowth, 0)
	if carry != 0 {
		return SpaceReport{}, errors.New("other growth budget overflow")
	}

	for index, disk := range input.Disks {
		if disk.Virtual == 0 {
			return SpaceReport{}, fmt.Errorf("disk %d has zero virtual capacity", index)
		}
		overhead := 1 + (disk.Virtual-1)/64
		peak, carry := bits.Add64(disk.Virtual, overhead, 0)
		if carry != 0 {
			return SpaceReport{}, fmt.Errorf("disk %d peak size overflow", index)
		}
		growth := peak - min(peak, disk.Reusable)
		required, carry = bits.Add64(required, growth, 0)
		if carry != 0 {
			return SpaceReport{}, fmt.Errorf("space budget overflow at disk %d", index)
		}
	}

	report := SpaceReport{Required: required}
	if input.Free < required {
		report.Shortfall = required - input.Free
		return report, fmt.Errorf("insufficient space: %d bytes free, %d required, %d short", input.Free, required, report.Shortfall)
	}
	return report, nil
}

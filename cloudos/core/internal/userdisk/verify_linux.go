package userdisk

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func recordGUIDs(entry record) (vhdx.GUID, vhdx.GUID, vhdx.GUID) {
	id, _ := vhdx.ParseGUID(entry.ID)
	diskID, _ := vhdx.ParseGUID(entry.GPTDiskID)
	partID, _ := vhdx.ParseGUID(entry.GPTPartitionID)
	return id, diskID, partID
}

func setImageID(file *os.File, entry record) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	layout, err := readLayout(file, info.Size(), entry.CapacityBytes)
	if err != nil {
		return err
	}
	id, _, _ := recordGUIDs(entry)
	_, err = file.WriteAt(id[:], layout.idOffset)
	return err
}

func verifyImage(ctx context.Context, file *os.File, entry record) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	stat, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !stat.Mode().IsRegular() || stat.Sys().(*syscall.Stat_t).Nlink != 1 {
		return 0, errors.New("personal disk is not a single-link regular file")
	}
	layout, err := readLayout(file, stat.Size(), entry.CapacityBytes)
	if err != nil {
		return 0, fmt.Errorf("inspect personal VHDX layout: %w", err)
	}
	info, err := vhdx.Inspect(fdPath(file))
	if err != nil {
		return 0, fmt.Errorf("inspect personal VHDX: %w", err)
	}
	id, diskID, partID := recordGUIDs(entry)
	if info.HasParent || info.Parent != nil || info.LeaveBlocksAllocated || info.HasPendingLog() || info.VirtualDiskID != id ||
		info.VirtualDiskSize != uint64(entry.CapacityBytes) || info.LogicalSectorSize != sectorBytes || info.BlockSize != blockBytes ||
		info.LogOffset != mib || info.LogLength != mib {
		return 0, errors.New("personal VHDX must be clean, dynamic, independent, and match its registration")
	}
	image, mapped, err := readPayload(ctx, file, layout, entry.CapacityBytes, stat.Size())
	if err != nil {
		return 0, err
	}
	if err := verifyGPT(image, entry.CapacityBytes, diskID, partID); err != nil {
		return 0, err
	}
	if err := verifyNTFS(image, partitionStartLBA, partitionSectors(entry.CapacityBytes)); err != nil {
		return 0, err
	}
	after, err := file.Stat()
	if err != nil {
		return 0, err
	}
	beforeNative, afterNative := stat.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if after.Size() != stat.Size() || !after.ModTime().Equal(stat.ModTime()) || beforeNative.Ctim != afterNative.Ctim ||
		beforeNative.Blocks != afterNative.Blocks || afterNative.Nlink != 1 {
		return 0, errors.New("personal disk changed during inspection")
	}
	if afterNative.Blocks < 0 || uint64(afterNative.Blocks) > math.MaxInt64/sectorBytes {
		return 0, errors.New("invalid personal disk allocation")
	}
	return remainingGrowth(entry.CapacityBytes, after.Size(), int64(afterNative.Blocks)*sectorBytes, mapped), ctx.Err()
}

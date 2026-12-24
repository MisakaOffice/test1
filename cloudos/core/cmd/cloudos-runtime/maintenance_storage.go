package main

import (
	"context"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/factorynative"
)

func storagePreview(ctx context.Context, pool bool) (any, error) {
	capacity, err := disklayout.InstalledStorageCapacity(ctx)
	if err == nil && capacity.CurrentVolumeBytes == nil && pool {
		total, free, probeErr := factorynative.InstancePoolVolumeCapacity(ctx)
		if probeErr == nil && total > 0 && free <= total && total <= capacity.CurrentPartitionBytes {
			capacity.CurrentVolumeBytes = &total
			capacity.VolumeFreeBytes = &free
		}
	}
	return capacity, err
}

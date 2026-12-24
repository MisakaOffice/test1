//go:build !linux

package factorynative

import (
	"context"
	"errors"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func WithInstancePool(context.Context, bool, *imagebundle.Manifest, func(systemcatalog.Catalog, InstancePreparation, string) error) error {
	return errors.ErrUnsupported
}

func InstanceInventory(context.Context) (systemcatalog.Snapshot, error) {
	return systemcatalog.Snapshot{}, errors.ErrUnsupported
}

func ListInstances(context.Context) (systemcatalog.Snapshot, error) {
	return systemcatalog.Snapshot{}, errors.ErrUnsupported
}

func InspectInstance(context.Context, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}

func InspectP3Instance(context.Context, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}

func DeployInstanceBoot(context.Context, string) (InstanceDeployment, error) {
	return InstanceDeployment{}, errors.ErrUnsupported
}

func StandaloneInstancePoolAvailable(context.Context) bool {
	return false
}

func StandaloneWindowsAvailable() bool { return false }

type CacheRepairReceipt struct {
	InstanceID    string `json:"instanceId"`
	FirmwareEntry string `json:"firmwareEntry"`
	Status        string `json:"status"`
}

func StandaloneCacheRepairAvailable(context.Context) bool { return false }

func RepairStandaloneCache(context.Context, func() error) (CacheRepairReceipt, error) {
	return CacheRepairReceipt{}, errors.ErrUnsupported
}

func InstancePoolVolumeCapacity(context.Context) (uint64, uint64, error) {
	return 0, 0, errors.ErrUnsupported
}

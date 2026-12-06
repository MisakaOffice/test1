//go:build !linux

package factorynative

import (
	"context"
	"errors"

	"clouddesktop/guestool/internal/imagebundle"
	"clouddesktop/guestool/internal/systemcatalog"
)

func WithInstancePool(context.Context, bool, *imagebundle.Manifest, func(systemcatalog.Catalog, InstancePreparation, string) error) error {
	return errors.ErrUnsupported
}

func InstanceInventory(context.Context) (systemcatalog.Snapshot, error) {
	return systemcatalog.Snapshot{}, errors.ErrUnsupported
}

func StandaloneInstancePoolAvailable(context.Context) bool {
	return false
}

func InstancePoolVolumeCapacity(context.Context) (uint64, uint64, error) {
	return 0, 0, errors.ErrUnsupported
}

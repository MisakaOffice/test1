//go:build !linux

package disklayout

import (
	"context"
	"errors"
)

func InstalledStorageCapacity(context.Context) (InstalledCapacity, error) {
	return InstalledCapacity{}, errors.ErrUnsupported
}

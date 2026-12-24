//go:build !linux

package disklayout

import (
	"context"
	"errors"
)

func ValidateInstalled(ctx context.Context, mounts Mounts, expected Identity) error {
	return errors.ErrUnsupported
}

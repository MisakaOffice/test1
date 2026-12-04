//go:build !linux

package disklayout

import (
	"context"
	"errors"
)

func PreviewInstall(ctx context.Context, request InstallRequest) (InstallPreview, error) {
	return InstallPreview{}, errors.ErrUnsupported
}

func InstallEmptyDisk(ctx context.Context, request InstallRequest) (Identity, error) {
	return Identity{}, errors.ErrUnsupported
}

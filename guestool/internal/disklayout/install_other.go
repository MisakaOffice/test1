//go:build !linux

package disklayout

import (
	"context"
	"errors"
)

func CheckInstallSource(ctx context.Context, path string) (string, error) {
	return "", errors.ErrUnsupported
}

func PreviewInstall(ctx context.Context, request InstallRequest) (InstallPreview, error) {
	return InstallPreview{}, errors.ErrUnsupported
}

func InstallEmptyDisk(ctx context.Context, request InstallRequest) (Identity, error) {
	return Identity{}, errors.ErrUnsupported
}

func InstallSelectedDisk(ctx context.Context, request InstallRequest) (InstallResult, error) {
	return InstallResult{}, errors.ErrUnsupported
}

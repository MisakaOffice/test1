//go:build !linux

package factorynative

import (
	"context"
	"errors"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func ResolveWindowsInstanceMode(context.Context, systemcatalog.WindowsResolution) (systemcatalog.Instance, error) {
	return systemcatalog.Instance{}, errors.ErrUnsupported
}

func CheckWindowsInstanceStart(context.Context, string) (string, error) {
	return "", errors.ErrUnsupported
}
func SelectWindowsInstanceMode(context.Context, string, string) error { return errors.ErrUnsupported }
func ArmWindowsInstanceStart(context.Context, string, string, func() error, func() error) error {
	return errors.ErrUnsupported
}
func ReconcileWindowsInstanceReturn(context.Context, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func SelectWindowsInstanceSlot(context.Context, string, string) error {
	return errors.ErrUnsupported
}

//go:build !linux

package factorynative

import (
	"context"
	"errors"
	"io"

	"clouddesktop/cloudos/core/internal/datadisk"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func withLinuxLANPool(context.Context, bool, func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error) error {
	return errors.ErrUnsupported
}

func InspectP3Layers(context.Context, string) (linuxstore.LayerState, error) {
	return linuxstore.LayerState{}, errors.ErrUnsupported
}
func RenameP3Instance(context.Context, string, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}
func SelectP3Slot(context.Context, string, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}
func ManageP3Draft(context.Context, string, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}
func SwitchP3Mode(context.Context, string, string, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}
func DeleteP3Instance(context.Context, string) error  { return errors.ErrUnsupported }
func RecoverP3Pool(context.Context) error             { return errors.ErrUnsupported }
func RecoverP3Instance(context.Context, string) error { return errors.ErrUnsupported }
func ExportP3Bundle(context.Context, string, io.Writer) (linuxbundle.Info, error) {
	return linuxbundle.Info{}, errors.ErrUnsupported
}
func ApplyP3Incremental(context.Context, string, io.ReaderAt, int64, string) (systemcatalog.System, error) {
	return systemcatalog.System{}, errors.ErrUnsupported
}
func ReleasePersonalDataDiskBindings(context.Context, string) error { return errors.ErrUnsupported }
func ListPersonalDataDisks(context.Context) ([]datadisk.Disk, error) {
	return nil, errors.ErrUnsupported
}
func CreatePersonalDataDisk(context.Context, string, string, int64) (datadisk.Disk, error) {
	return datadisk.Disk{}, errors.ErrUnsupported
}
func BindPersonalDataDisk(context.Context, string, string, string, string, bool) (datadisk.Disk, error) {
	return datadisk.Disk{}, errors.ErrUnsupported
}

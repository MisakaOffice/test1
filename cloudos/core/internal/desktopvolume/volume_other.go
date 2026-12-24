//go:build !linux

package desktopvolume

import (
	"context"
	"errors"
	"os"
)

var errLinuxOnly = errors.New("desktopvolume: preinstalled Windows volume operations require Linux")

func (Volume) Check(context.Context) error        { return errLinuxOnly }
func (Volume) CheckOffline(context.Context) error { return errLinuxOnly }
func (Volume) Capture(context.Context, *os.File, func(int64, int64)) error {
	return errLinuxOnly
}
func (Volume) Restore(context.Context, *os.File, string) error { return errLinuxOnly }
func (Volume) RestoreWithProgress(context.Context, *os.File, string, func(string, int64, int64)) error {
	return errLinuxOnly
}
func (Volume) Schedule(context.Context) error { return errLinuxOnly }

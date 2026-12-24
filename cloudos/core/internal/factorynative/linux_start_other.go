//go:build !linux

package factorynative

import (
	"context"
	"errors"
	"os"
)

func CheckP3Start(context.Context, string) error             { return errors.ErrUnsupported }
func CheckP3StartSlot(context.Context, string, string) error { return errors.ErrUnsupported }
func ArmP3Start(context.Context, string, string, func() error, func() error) error {
	return errors.ErrUnsupported
}
func ArmP3StartSlot(context.Context, string, string, string, func() error, func() error) error {
	return errors.ErrUnsupported
}
func RememberImportedLinuxFiles(*os.Root, *os.Root, string, string, string, ...string) error {
	return errors.ErrUnsupported
}

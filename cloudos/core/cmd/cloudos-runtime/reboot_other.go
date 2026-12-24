//go:build !linux

package main

import (
	"context"
	"errors"
)

func scheduleFastReboot(context.Context) error { return errors.ErrUnsupported }
func runFastReboot() error                     { return errors.ErrUnsupported }

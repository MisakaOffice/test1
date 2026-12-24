//go:build !linux

package main

import (
	"context"
	"errors"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func useReadyBoot(context.Context, string, string) (bool, string, error) { return false, "", nil }
func awaitReadyBoot(string, string) error                                { return errors.ErrUnsupported }
func requestWindowsPrewarm(context.Context, string, ...string) error     { return errors.ErrUnsupported }
func runPrewarmDaemon() error                                            { return errors.ErrUnsupported }
func prewarmDefaultInstance() error                                      { return errors.ErrUnsupported }
func scheduleInventoryPrewarm(systemcatalog.Snapshot)                    {}

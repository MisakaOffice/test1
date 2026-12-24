//go:build !linux

package linuximage

import (
	"context"
	"errors"
)

const (
	DefaultRootHelperPath     = "/usr/local/libexec/cloudos-linux-root"
	DefaultShutdownHelperPath = "/usr/local/libexec/cloudos-linux-shutdown"
)

func UpgradeSlotInitrdForWinCache(_ context.Context, _, _, _, _ string) error {
	return errors.New("Linux initramfs WINCACHE upgrade requires Linux")
}

func ValidateWinCacheSlot(_ context.Context, _, _, _ string) error {
	return errors.New("Linux initramfs WINCACHE validation requires Linux")
}

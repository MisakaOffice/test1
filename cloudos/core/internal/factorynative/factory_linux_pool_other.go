//go:build !linux

package factorynative

import (
	"context"
	"errors"
	"os"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func FactoryLinuxPoolAvailable(context.Context) bool {
	return false
}

func WithFactoryLinuxPool(context.Context, func(disklayout.LinuxPoolIdentity, *os.File, int64) error) error {
	return errors.New("factory Linux pool requires Linux")
}

func WithFactoryLinuxCacheSession(context.Context, bool, func(disklayout.LinuxPoolIdentity, *os.File, int64, *linuxstore.CachePool, string) error) error {
	return errors.New("factory Linux WINCACHE session requires Linux")
}

func EnsureLinuxCacheDirectory(string) error {
	return errors.New("factory Linux WINCACHE directory requires Linux")
}

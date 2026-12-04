//go:build !windows && !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !illumos

package layerstore

import (
	"errors"
	"os"
)

func lockStore(*os.Root, bool) (func() error, error) {
	return nil, errors.New("offline layer store locking is not available on this platform")
}

//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !illumos && !windows

package distchunk

import (
	"errors"
	"os"
)

func lockJournal(*os.File) error { return errors.ErrUnsupported }

func syncDirectory(*os.File) error { return errors.ErrUnsupported }

func requireSingleLink(*os.File, os.FileInfo) error { return errors.ErrUnsupported }

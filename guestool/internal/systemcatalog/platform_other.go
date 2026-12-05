//go:build !linux && !windows

package systemcatalog

import (
	"errors"
	"os"
)

func lockCatalog(*os.File, bool) error {
	return errors.ErrUnsupported
}

func privateOwner(os.FileInfo) bool {
	return false
}

func fileIdentity(*os.File, os.FileInfo) string {
	return ""
}

func sameMount(*os.File, *os.File) bool {
	return false
}

func syncDirectory(*os.File) error {
	return errors.ErrUnsupported
}

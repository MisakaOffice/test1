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

func trustedCacheParent(info os.FileInfo) bool {
	return privateOwner(info)
}

func fileIdentity(*os.File, os.FileInfo) string {
	return ""
}

func sameMount(*os.File, *os.File) bool {
	return false
}

func changeStamp(os.FileInfo) int64 {
	return -1
}

func syncDirectory(*os.File) error {
	return errors.ErrUnsupported
}

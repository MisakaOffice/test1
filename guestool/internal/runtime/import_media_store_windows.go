package runtime

import (
	"errors"
	"os"
	"syscall"
)

func publishImportMediaDirectory(source, destination string) error {
	if err := syscall.Rename(source, destination); err != nil {
		return &os.LinkError{Op: "MoveFile", Old: source, New: destination, Err: err}
	}
	return nil
}

func importMediaPlatformDiskFull(err error) bool {
	const (
		errorHandleDiskFull    = syscall.Errno(39)
		errorDiskFull          = syscall.Errno(112)
		errorDiskQuotaExceeded = syscall.Errno(1295)
	)
	return errors.Is(err, errorHandleDiskFull) || errors.Is(err, errorDiskFull) || errors.Is(err, errorDiskQuotaExceeded)
}

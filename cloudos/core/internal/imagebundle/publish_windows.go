package imagebundle

import (
	"os"
	"syscall"
)

func publishNoReplace(source, destination string) error {
	from, err := syscall.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	if err := syscall.MoveFile(from, to); err != nil {
		return &os.LinkError{Op: "MoveFile", Old: source, New: destination, Err: err}
	}
	return nil
}

func syncDir(string) error { return nil }

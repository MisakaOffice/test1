package layerstore

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func lockStore(root *os.Root, readOnly bool) (func() error, error) {
	image, err := openRegular(root, baseName)
	if err != nil {
		return nil, err
	}
	const (
		failImmediately = 1
		exclusiveLock   = 2
		lockViolation   = syscall.Errno(33)
		lockOffset      = 1 << 62
	)
	flags := uintptr(failImmediately)
	if !readOnly {
		flags |= exclusiveLock
	}
	offset := syscall.Overlapped{Offset: uint32(lockOffset & 0xffffffff), OffsetHigh: lockOffset >> 32}
	if ok, _, err := lockFileEx.Call(image.Fd(), flags, 0, 1, 0, uintptr(unsafe.Pointer(&offset))); ok == 0 {
		image.Close()
		if errors.Is(err, lockViolation) {
			return nil, ErrBusy
		}
		return nil, fmt.Errorf("lock layer store baseline: %w", err)
	}
	return image.Close, nil
}

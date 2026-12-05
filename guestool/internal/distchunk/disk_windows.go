package distchunk

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func lockJournal(file *os.File) error {
	const lockOffset = 1 << 62
	offset := syscall.Overlapped{OffsetHigh: lockOffset >> 32}
	if ok, _, err := lockFileEx.Call(file.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&offset))); ok == 0 {
		if errors.Is(err, syscall.Errno(33)) {
			return ErrReceiverBusy
		}
		return err
	}
	return nil
}

func syncDirectory(*os.File) error { return nil }

func requireSingleLink(file *os.File, _ os.FileInfo) error {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if info.NumberOfLinks != 1 {
		return errors.New("staging file must have exactly one directory link")
	}
	return nil
}

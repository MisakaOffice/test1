package systemcatalog

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func lockCatalog(file *os.File, exclusive bool) error {
	flags := uintptr(1)
	if exclusive {
		flags |= 2
	}
	var overlapped syscall.Overlapped
	result, _, err := lockFileEx.Call(file.Fd(), flags, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if result != 0 {
		return nil
	}
	if err == syscall.Errno(33) {
		return ErrBusy
	}
	return err
}

func privateOwner(os.FileInfo) bool {
	return true
}

func trustedCacheParent(info os.FileInfo) bool {
	return privateOwner(info)
}

func fileIdentity(file *os.File, _ os.FileInfo) string {
	var info syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info) != nil || info.NumberOfLinks != 1 {
		return ""
	}
	return fmt.Sprintf("%08x%08x", info.FileIndexHigh, info.FileIndexLow)
}

func sameMount(first, second *os.File) bool {
	var left, right syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(first.Fd()), &left) == nil &&
		syscall.GetFileInformationByHandle(syscall.Handle(second.Fd()), &right) == nil &&
		left.VolumeSerialNumber == right.VolumeSerialNumber
}

func changeStamp(os.FileInfo) int64 {
	return -1
}

func syncDirectory(*os.File) error {
	return nil
}

package linuxlan

import (
	"syscall"
	"unsafe"
)

func availableBytes(dir string) uint64 {
	path, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var available uint64
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")
	ok, _, _ := proc.Call(uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&available)), 0, 0)
	if ok == 0 {
		return 0
	}
	return available
}

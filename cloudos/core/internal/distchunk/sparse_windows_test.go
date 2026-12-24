package distchunk

import (
	"syscall"
	"testing"
	"unsafe"
)

func allocatedCandidateBytes(t *testing.T, path string) int64 {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	var high uint32
	getSize := syscall.NewLazyDLL("kernel32.dll").NewProc("GetCompressedFileSizeW")
	low, _, err := getSize.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&high)))
	if uint32(low) == ^uint32(0) && err != syscall.Errno(0) {
		t.Fatal(err)
	}
	return int64(uint64(high)<<32 | uint64(uint32(low)))
}

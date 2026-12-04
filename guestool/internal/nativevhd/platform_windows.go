package nativevhd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")

func plain(info fs.FileInfo) bool {
	const forbidden = 0x400 | 0x800 | 0x4000
	return info.Sys().(*syscall.Win32FileAttributeData).FileAttributes&forbidden == 0
}

func requireLocalVolume(volume string) error {
	path, err := syscall.UTF16PtrFromString(volume)
	if err != nil {
		return err
	}
	const (
		removable = 2
		fixed     = 3
		cdrom     = 5
		ramdisk   = 6
	)
	driveType, _, _ := kernel.NewProc("GetDriveTypeW").Call(uintptr(unsafe.Pointer(path)))
	switch driveType {
	case removable, fixed, cdrom, ramdisk:
		return nil
	default:
		return fmt.Errorf("%s is not a local volume", volume)
	}
}

func sameVolume(root *os.Root, file *os.File) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	var dirInfo, info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(dir.Fd()), &dirInfo); err != nil {
		return err
	}
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if dirInfo.VolumeSerialNumber != info.VolumeSerialNumber {
		return fmt.Errorf("%q %w", file.Name(), errCrossVolume)
	}
	return nil
}

func properties(file *os.File, _ fs.FileInfo) (fileProperties, error) {
	var basic syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &basic); err != nil {
		return fileProperties{}, err
	}
	var standard struct {
		allocationSize int64
		endOfFile      int64
		linkCount      uint32
		deletePending  byte
		directory      byte
	}
	const fileStandardInfo = 1
	ok, _, err := kernel.NewProc("GetFileInformationByHandleEx").Call(file.Fd(), fileStandardInfo, uintptr(unsafe.Pointer(&standard)), unsafe.Sizeof(standard))
	runtime.KeepAlive(file)
	if ok == 0 {
		return fileProperties{}, err
	}
	if standard.allocationSize < 0 {
		return fileProperties{}, errors.New("invalid file allocation size")
	}
	const sparseFile = 0x200
	return fileProperties{links: uint64(basic.NumberOfLinks), allocated: uint64(standard.allocationSize), sparse: basic.FileAttributes&sparseFile != 0}, nil
}

func clearSparse(file *os.File) error {
	const setSparse = 0x900c4
	var flag byte
	var returned uint32
	return syscall.DeviceIoControl(syscall.Handle(file.Fd()), setSparse, &flag, 1, nil, 0, &returned, nil)
}

func makeRemovable(root *os.Root, name string) error {
	return root.Chmod(name, 0o600)
}

func sealFile(root *os.Root, name string) error { return root.Chmod(name, 0o444) }

func lockFile(file *os.File, write bool) error {
	const (
		failImmediately = 1
		exclusiveLock   = 2
		lockViolation   = syscall.Errno(33)
	)
	flags := uintptr(failImmediately)
	if write {
		flags |= exclusiveLock
	}
	offset := syscall.Overlapped{OffsetHigh: 1 << 30}
	ok, _, err := kernel.NewProc("LockFileEx").Call(file.Fd(), flags, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	runtime.KeepAlive(file)
	if ok == 0 && errors.Is(err, lockViolation) {
		return ErrBusy
	}
	if ok == 0 {
		return err
	}
	return nil
}

func freeSpace(root *os.Root) (uint64, error) {
	path, err := syscall.UTF16PtrFromString(root.Name())
	if err != nil {
		return 0, err
	}
	var available uint64
	ok, _, err := kernel.NewProc("GetDiskFreeSpaceExW").Call(uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&available)), 0, 0)
	if ok == 0 {
		return 0, err
	}
	return available, nil
}

func syncDirectory(_ *os.Root) error { return nil }

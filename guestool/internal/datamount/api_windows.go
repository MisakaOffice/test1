package datamount

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	systemDirectoryProc = kernel32.NewProc("GetSystemDirectoryW")
	loadSystemDLLProc   = kernel32.NewProc("LoadLibraryExW")
)

type nativeProc struct {
	load func() (*syscall.Proc, error)
	once sync.Once
	proc *syscall.Proc
	err  error
}

func systemDLL(name string) func(string) *nativeProc {
	var once sync.Once
	var dll *syscall.DLL
	var loadErr error
	return func(procName string) *nativeProc {
		return &nativeProc{load: func() (*syscall.Proc, error) {
			once.Do(func() {
				const searchSystem32 = 0x0800
				ptr, _ := syscall.UTF16PtrFromString(name)
				handle, _, err := loadSystemDLLProc.Call(uintptr(unsafe.Pointer(ptr)), 0, searchSystem32)
				if handle == 0 {
					loadErr = winError("load system "+name, err)
					return
				}
				dll = &syscall.DLL{Name: name, Handle: syscall.Handle(handle)}
			})
			if loadErr != nil {
				return nil, loadErr
			}
			return dll.FindProc(procName)
		}}
	}
}

func (call *nativeProc) address() (uintptr, error) {
	call.once.Do(func() { call.proc, call.err = call.load() })
	if call.err != nil {
		return 0, call.err
	}
	return call.proc.Addr(), nil
}

func systemDirectory() (string, error) {
	var buffer [1024]uint16
	count, _, err := systemDirectoryProc.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if count == 0 || count >= uintptr(len(buffer)) {
		return "", winError("GetSystemDirectoryW", err)
	}
	directory := syscall.UTF16ToString(buffer[:count])
	if !filepath.IsAbs(directory) || len(filepath.VolumeName(directory)) != 2 {
		return "", errors.New("Windows system directory is not on a direct local path")
	}
	return directory, nil
}

func winError(operation string, err error) error {
	if err == nil || errors.Is(err, syscall.Errno(0)) {
		return errors.New(operation + " failed")
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func statusError(operation string, status uintptr) error {
	if status == 0 {
		return nil
	}
	return winError(operation, syscall.Errno(status))
}

func openPath(path string, access, share, flags uint32) (syscall.Handle, error) {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(ptr, access, share, nil, syscall.OPEN_EXISTING, flags, 0)
}

func ioctl(handle syscall.Handle, code uint32, input, output []byte) ([]byte, error) {
	var returned uint32
	err := syscall.DeviceIoControl(handle, code, unsafe.SliceData(input), uint32(len(input)), unsafe.SliceData(output), uint32(len(output)), &returned, nil)
	if err != nil {
		return nil, err
	}
	if returned > uint32(len(output)) {
		return nil, errors.New("invalid DeviceIoControl result length")
	}
	return output[:returned], nil
}

func absent(err error) bool {
	return errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND)
}

const fileShareAll = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE

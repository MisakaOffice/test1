package vhdxprep

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	fileEncrypted  = 0x4000
	fileCompressed = 0x0800
	fileSparse     = 0x0200
	fileOffline    = 0x1000
)

type checkedPath struct {
	path   string
	handle syscall.Handle
	info   syscall.ByHandleFileInformation
}

func (path checkedPath) close() { syscall.CloseHandle(path.handle) }

func (path checkedPath) fileSize() uint64 {
	return uint64(path.info.FileSizeHigh)<<32 | uint64(path.info.FileSizeLow)
}

func finalPath(handle syscall.Handle) (string, error) {
	var buffer [2048]uint16
	const volumeNameGUID = 1
	length, _, err := kernel.NewProc("GetFinalPathNameByHandleW").Call(uintptr(handle), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), volumeNameGUID)
	if length == 0 || length >= uintptr(len(buffer)) {
		return "", fmt.Errorf("get canonical volume-relative path: %w", err)
	}
	return syscall.UTF16ToString(buffer[:length]), nil
}

func checkPath(path string, directory, singleLink bool, access, share uint32) (checkedPath, error) {
	handle, err := openHandle(path, access, share, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return checkedPath{}, err
	}
	info := syscall.ByHandleFileInformation{}
	if err := syscall.GetFileInformationByHandle(handle, &info); err != nil {
		syscall.CloseHandle(handle)
		return checkedPath{}, fmt.Errorf("inspect %s: %w", path, err)
	}
	actual, err := finalPath(handle)
	if (info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0) != directory ||
		info.FileAttributes&(syscall.FILE_ATTRIBUTE_REPARSE_POINT|fileEncrypted|fileCompressed|fileSparse|fileOffline) != 0 ||
		(!directory && singleLink && info.NumberOfLinks != 1) || err != nil || !strings.EqualFold(actual, path) {
		syscall.CloseHandle(handle)
		return checkedPath{}, fmt.Errorf("refusing aliased, redirected, unsupported or wrong-type path %s (resolved %q): %v", path, actual, err)
	}
	return checkedPath{path: path, handle: handle, info: info}, nil
}

func volumePath(volume volumeName, relative string) string { return volume.guidRoot + relative[1:] }

func checkedTree(volume volumeName, relative string, directory, singleLink bool, access, share uint32, keep func(checkedPath)) (checkedPath, error) {
	parts, err := safeComponents(relative)
	if err != nil {
		return checkedPath{}, err
	}
	for index := 1; index < len(parts); index++ {
		ancestor := volume.guidRoot + strings.Join(parts[:index], `\`)
		entry, err := checkPath(ancestor, true, false, fileReadAttrs, fileShare)
		if err != nil {
			return checkedPath{}, err
		}
		if keep != nil {
			keep(entry)
		} else {
			defer entry.close()
		}
	}
	return checkPath(volumePath(volume, relative), directory, singleLink, access, share)
}

func missing(err error) bool {
	return errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND)
}

func expectAbsent(volume volumeName, relative string) (bool, error) {
	if _, err := safeComponents(relative); err != nil {
		return false, err
	}
	attrs, err := syscall.GetFileAttributes(utf16Ptr(volumePath(volume, relative)))
	if missing(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", relative, err)
	}
	if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false, fmt.Errorf("refusing reparse point %s", relative)
	}
	return false, nil
}

func checkMotW(path string) error {
	handle, err := openHandle(path+":Zone.Identifier:$DATA", syscall.GENERIC_READ, fileShare, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err == nil {
		syscall.CloseHandle(handle)
		return fmt.Errorf("%s has a Mark of the Web; review its source and trust manually", path)
	}
	if !missing(err) {
		return fmt.Errorf("cannot check Mark of the Web: %w", err)
	}
	return nil
}

func writeNewAtomic(path string, contents []byte) error {
	separator := strings.LastIndexByte(path, '\\')
	file, err := os.CreateTemp(path[:separator], ".vhdxprep-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(contents); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	const moveWriteThrough = 0x8
	ok, _, err := kernel.NewProc("MoveFileExW").Call(uintptr(unsafe.Pointer(utf16Ptr(file.Name()))), uintptr(unsafe.Pointer(utf16Ptr(path))), moveWriteThrough)
	if ok == 0 {
		return fmt.Errorf("publish new file %s without overwriting: %w", path, err)
	}
	return nil
}

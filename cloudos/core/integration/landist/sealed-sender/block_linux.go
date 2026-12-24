package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func openReadonlyBlock(spec region) (imagebundle.Source, *os.File, error) {
	var source imagebundle.Source
	if !filepath.IsAbs(spec.Path) || spec.Offset != 0 || spec.Size <= 0 || spec.Size%512 != 0 || spec.Size > imagebundle.MaxMemberSize {
		return source, nil, errors.New("read-only block V0 requires one exact sector-aligned device")
	}
	info, err := os.Lstat(spec.Path)
	if err != nil {
		return source, nil, err
	}
	if info.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice {
		return source, nil, errors.New("read-only block V0 must name a Linux block device, not a file or symlink")
	}
	fd, err := syscall.Open(spec.Path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return source, nil, err
	}
	file := os.NewFile(uintptr(fd), spec.Path)
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice {
		_ = file.Close()
		return source, nil, errors.New("read-only block V0 changed while opening")
	}
	const blkroget, blkgetsize64 = 0x125e, 0x80081272
	var readonly int32
	_, _, status := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), blkroget, uintptr(unsafe.Pointer(&readonly)))
	if status != 0 || readonly != 1 {
		_ = file.Close()
		return source, nil, errors.New("read-only block V0 does not have kernel write protection")
	}
	var size uint64
	_, _, status = syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), blkgetsize64, uintptr(unsafe.Pointer(&size)))
	if status != 0 || size != uint64(spec.Size) {
		_ = file.Close()
		return source, nil, errors.New("read-only block V0 size does not match the sealed byte count")
	}
	return imagebundle.Source{Reader: io.NewSectionReader(file, 0, spec.Size), Size: spec.Size, SHA256: spec.SHA256}, file, nil
}

package imagebundle

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

func publishNoReplace(source, destination string) error {
	traps := map[string]uintptr{"386": 353, "amd64": 316, "arm": 382, "arm64": 276, "loong64": 276, "riscv64": 276,
		"mips": 4351, "mipsle": 4351, "mips64": 5311, "mips64le": 5311, "ppc64": 357, "ppc64le": 357, "s390x": 347}
	trap := traps[runtime.GOARCH]
	if trap == 0 {
		return os.Link(source, destination)
	}
	from, err := syscall.BytePtrFromString(source)
	if err != nil {
		return err
	}
	to, err := syscall.BytePtrFromString(destination)
	if err != nil {
		return err
	}
	workingDirectory := -100
	for {
		_, _, errno := syscall.Syscall6(trap, uintptr(workingDirectory), uintptr(unsafe.Pointer(from)), uintptr(workingDirectory), uintptr(unsafe.Pointer(to)), 1, 0)
		switch errno {
		case 0:
			return nil
		case syscall.EINTR:
			continue
		case syscall.ENOSYS, syscall.EINVAL, syscall.EOPNOTSUPP:
			return os.Link(source, destination)
		default:
			return &os.LinkError{Op: "renameat2", Old: source, New: destination, Err: errno}
		}
	}
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

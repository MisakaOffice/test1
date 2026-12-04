package runtime

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

func publishImportMediaDirectory(source, destination string) error {
	const renameNoReplace = 1
	workingDir := -100
	from, err := syscall.BytePtrFromString(source)
	if err != nil {
		return err
	}
	to, err := syscall.BytePtrFromString(destination)
	if err != nil {
		return err
	}
	sysRenameat2 := importMediaRenameat2Trap()
	if sysRenameat2 == 0 {
		return errors.ErrUnsupported
	}
	for {
		_, _, errno := syscall.Syscall6(sysRenameat2, uintptr(workingDir), uintptr(unsafe.Pointer(from)), uintptr(workingDir), uintptr(unsafe.Pointer(to)), renameNoReplace, 0)
		switch errno {
		case 0:
			return nil
		case syscall.EINTR:
			continue
		default:
			return &os.LinkError{Op: "renameat2", Old: source, New: destination, Err: errno}
		}
	}
}

func importMediaRenameat2Trap() uintptr {
	switch runtime.GOARCH {
	case "386":
		return 353
	case "amd64":
		return 316
	case "arm":
		return 382
	case "arm64", "loong64", "riscv64":
		return 276
	case "mips", "mipsle":
		return 4351
	case "mips64", "mips64le":
		return 5311
	case "ppc64", "ppc64le":
		return 357
	case "s390x":
		return 347
	default:
		return 0
	}
}

package disklayout

import (
	"os"
	"syscall"
)

func makeSparse(file *os.File) error {
	const fsctlSetSparse = 0x900c4
	var transferred uint32
	return syscall.DeviceIoControl(syscall.Handle(file.Fd()), fsctlSetSparse, nil, 0, nil, 0, &transferred, nil)
}

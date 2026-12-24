package layerboot

import (
	"os"
	"syscall"
)

func markNTFSTestSparse(file *os.File) error {
	const fsctlSetSparse = 0x000900c4
	var returned uint32
	return syscall.DeviceIoControl(syscall.Handle(file.Fd()), fsctlSetSparse, nil, 0, nil, 0, &returned, nil)
}

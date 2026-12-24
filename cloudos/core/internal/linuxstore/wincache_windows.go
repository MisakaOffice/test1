package linuxstore

import (
	"os"
	"syscall"
)

func exclusiveImage(file *os.File, _ os.FileInfo) bool {
	var info syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info) == nil && info.NumberOfLinks == 1 && info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func defaultWorkingLayerDriver() WorkingLayerDriver {
	return DirWorkingLayer{}
}

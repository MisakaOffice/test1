package factorynative

import (
	"os"
	"path/filepath"
	"syscall"
)

const espReadFlags = 0

func singleESPLink(file *os.File, _ os.FileInfo) bool {
	var info syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info) == nil && info.NumberOfLinks == 1 && info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func syncESPDirectory(*os.Root) error { return nil }

func renameESPNoReplace(pool, dir *os.Root, stage, name string) error {
	from, err := syscall.UTF16PtrFromString(filepath.Join(pool.Name(), stage))
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(filepath.Join(dir.Name(), name))
	if err != nil {
		return err
	}
	return syscall.MoveFile(from, to)
}

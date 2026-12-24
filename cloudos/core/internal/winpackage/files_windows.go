package winpackage

import (
	"fmt"
	"os"
	"syscall"
)

func isLink(info os.FileInfo) bool {
	attributes := info.Sys().(*syscall.Win32FileAttributeData).FileAttributes
	return attributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func openPackageFile(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func checkSingleLink(file *os.File, _ os.FileInfo) error {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%w: file is linked or a reparse point", errInvalidPackage)
	}
	return nil
}

//go:build unix

package winpackage

import (
	"fmt"
	"os"
	"syscall"
)

func isLink(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

func openPackageFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func checkSingleLink(_ *os.File, info os.FileInfo) error {
	if info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return fmt.Errorf("%w: file has hard links", errInvalidPackage)
	}
	return nil
}

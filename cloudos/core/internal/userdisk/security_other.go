//go:build !linux

package userdisk

import "os"

func ProtectNTFSHostFile(*os.File) error {
	return ErrUnsupported
}

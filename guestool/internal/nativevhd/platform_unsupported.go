//go:build !linux && !windows

package nativevhd

import (
	"errors"
	"io/fs"
	"os"
)

var errUnsupported = errors.New("native VHDX cache is only supported on Linux and Windows")

func plain(info fs.FileInfo) bool     { return info.Mode()&os.ModeSymlink == 0 }
func requireLocalVolume(string) error { return errUnsupported }

func sameVolume(*os.Root, *os.File) error { return errUnsupported }

func properties(*os.File, fs.FileInfo) (fileProperties, error) {
	return fileProperties{}, errUnsupported
}
func clearSparse(*os.File) error           { return errUnsupported }
func makeRemovable(*os.Root, string) error { return errUnsupported }
func sealFile(*os.Root, string) error      { return errUnsupported }

func lockFile(*os.File, bool) error { return errUnsupported }

func freeSpace(*os.Root) (uint64, error) { return 0, errUnsupported }

func syncDirectory(*os.Root) error { return errUnsupported }

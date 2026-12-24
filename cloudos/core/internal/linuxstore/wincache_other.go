//go:build !linux && !windows

package linuxstore

import "os"

func exclusiveImage(*os.File, os.FileInfo) bool {
	return true
}

func defaultWorkingLayerDriver() WorkingLayerDriver {
	return DirWorkingLayer{}
}

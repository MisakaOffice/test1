//go:build !windows

package layerboot

import "os"

func markNTFSTestSparse(*os.File) error { return nil }

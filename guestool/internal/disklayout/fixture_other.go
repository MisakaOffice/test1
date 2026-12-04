//go:build !windows

package disklayout

import "os"

func makeSparse(file *os.File) error {
	return nil
}

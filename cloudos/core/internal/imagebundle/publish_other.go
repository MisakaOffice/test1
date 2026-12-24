//go:build !linux && !windows

package imagebundle

import (
	"errors"
	"os"
)

func publishNoReplace(source, destination string) error { return os.Link(source, destination) }

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

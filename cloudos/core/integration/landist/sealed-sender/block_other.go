//go:build !linux

package main

import (
	"errors"
	"os"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func openReadonlyBlock(region) (imagebundle.Source, *os.File, error) {
	return imagebundle.Source{}, nil, errors.New("read-only block V0 requires Linux")
}

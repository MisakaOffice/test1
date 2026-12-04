//go:build !linux

package factorynative

import (
	"context"
	"errors"
)

func prepareCompositionDiscard(_ context.Context, image *diskImage) error {
	if hasDiscardedBlocks(image) {
		return errors.New("discarded blocks require offline Windows NTFS allocation proof on Linux")
	}
	return nil
}

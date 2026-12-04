//go:build !linux

package runtime

import (
	"context"
	"errors"
)

func withImportMediaVolume(ctx context.Context, _ string, _ func(importMediaVolume) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return &Error{Code: "import-media-unsupported-platform", Operation: "mount import media", Err: errors.New("requires Linux")}
}

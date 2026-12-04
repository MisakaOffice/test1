//go:build !linux

package runtime

import (
	"context"
	"errors"
)

func ListPortableDevices(ctx context.Context) ([]ImportMediaDevice, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, &Error{Code: "import-media-unsupported-platform", Operation: "list portable media", Err: errors.New("requires Linux")}
}

func withPortableReadVolume(ctx context.Context, id string, use func(importMediaVolume) error) error {
	return withImportMediaVolume(ctx, id, use)
}

func withPortableWriteVolume(ctx context.Context, _, _ string, _ int64, _ func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return &Error{Code: "import-media-unsupported-platform", Operation: "mount portable media for writing", Err: errors.New("requires Linux")}
}

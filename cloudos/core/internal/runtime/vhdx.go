package runtime

import (
	"context"
	"fmt"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func VerifyVHDX(_ context.Context, path string) (*vhdx.Info, error) {
	info, err := vhdx.Inspect(path)
	if err != nil {
		return nil, &Error{Code: "invalid-vhdx", Operation: "verify vhdx", Path: path, Err: err}
	}
	return info, nil
}

func verifyVHDXSize(path string, expected uint64) error {
	info, err := vhdx.Inspect(path)
	if err != nil {
		return &Error{Code: "invalid-vhdx", Operation: "verify vhdx", Path: path, Err: err}
	}
	if info.VirtualDiskSize != expected {
		return &Error{Code: "invalid-vhdx", Operation: "verify vhdx", Path: path, Err: fmt.Errorf("virtual size %d, want %d", info.VirtualDiskSize, expected)}
	}
	return nil
}

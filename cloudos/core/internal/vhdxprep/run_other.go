//go:build !windows

package vhdxprep

import (
	"context"
	"errors"
)

func runPlatform(context.Context, Config) (Result, error) {
	return Result{}, errors.New("cloudos-vhdxprep requires Windows PE; no operation was performed")
}

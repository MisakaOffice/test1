//go:build !linux

package factorynative

import (
	"context"
	"errors"
)

func Run(context.Context, string) (Result, error) {
	return Result{}, errors.New("factory-native only runs on Linux CloudOS")
}

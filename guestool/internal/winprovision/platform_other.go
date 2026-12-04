//go:build !windows

package winprovision

import (
	"context"
	"errors"
)

func guardPE(context.Context, string) error {
	return errors.New("offline servicing is available only in Windows PE")
}
func systemTool(context.Context, string, ...string) (string, error) {
	return "", errors.New("Windows PE required")
}

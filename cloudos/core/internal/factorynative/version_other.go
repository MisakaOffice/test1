//go:build !linux

package factorynative

import (
	"context"
	"errors"
)

func RunVersion(context.Context, string) (VersionResult, error) {
	return VersionResult{}, errors.New("baseline operations only run on Linux CloudOS")
}

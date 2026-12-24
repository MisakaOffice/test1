//go:build !linux

package disklayout

import (
	"context"
	"errors"
)

func PreviewExpansion(_ context.Context, request ExpandRequest) (ExpandPreview, error) {
	if err := validateExpandRequest(request); err != nil {
		return ExpandPreview{}, err
	}
	return ExpandPreview{}, errors.New("offline expansion preview is supported only on Linux")
}

func RehearseRawExpansion(_ context.Context, request RawExpandRequest) (RawExpandResult, error) {
	if err := validateRawExpansion(request); err != nil {
		return RawExpandResult{}, err
	}
	return RawExpandResult{}, errors.New("raw image expansion rehearsal requires Linux and ntfsresize")
}

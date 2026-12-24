//go:build !linux

package factorynative

import (
	"context"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
)

func InspectDistribution(context.Context) (DistributionState, error) {
	return DistributionState{}, ErrDistributionUnavailable
}

func ExportDistribution(context.Context, func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	return ErrDistributionUnavailable
}

func PreviewDistribution(context.Context, imagebundle.Manifest) (DistributionPreview, error) {
	return DistributionPreview{}, ErrDistributionUnavailable
}

func StageDistribution(context.Context, imagebundle.Manifest, string, DistributionUse) error {
	return ErrDistributionUnavailable
}

func InstallDistribution(context.Context, imagebundle.Manifest, string) (DistributionReceipt, error) {
	return DistributionReceipt{}, ErrDistributionUnavailable
}

func RegisterDistributionRelease(context.Context, string, *imagerelease.History) error {
	return ErrDistributionUnavailable
}

func DiscardDistribution(context.Context, imagebundle.Manifest, string) error {
	return ErrDistributionUnavailable
}

func ProvisionBlankDistribution(context.Context, BlankDistributionProvision) (DistributionState, error) {
	return DistributionState{}, ErrDistributionUnavailable
}

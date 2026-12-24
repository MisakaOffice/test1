//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lanservice"
)

func newLANService() *lanservice.Service {
	name, err := os.Hostname()
	if err != nil || name == "" || len(name) > 128 || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		name = "CloudOS"
	}
	return lanservice.New(lanservice.Config{
		Backend: nativeLANBackend{},
		LinuxBackend: func(instance string) lanservice.Backend {
			return newPoolLAN(instance, factorynative.WithLinuxLANPool)
		},
		Name:     name,
		CacheDir: "/var/lib/cloudos-lan/index",
	})
}

func validateLANLocalState(state factorynative.DistributionState, err error) (factorynative.DistributionState, error) {
	if err == nil && !imagerelease.ValidSystemID(state.SystemID) {
		return factorynative.DistributionState{}, errors.New("无效的本机映像系统标识")
	}
	return state, err
}

type nativeLANBackend struct{}

func (nativeLANBackend) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	return validateLANLocalState(factorynative.InspectDistribution(ctx))
}

func (nativeLANBackend) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	return factorynative.ExportDistribution(ctx, use)
}

func (nativeLANBackend) Preview(ctx context.Context, manifest imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	return factorynative.PreviewDistribution(ctx, manifest)
}

func (nativeLANBackend) Stage(ctx context.Context, manifest imagebundle.Manifest, token string, use factorynative.DistributionUse) error {
	return factorynative.StageDistribution(ctx, manifest, token, use)
}

func (nativeLANBackend) Install(ctx context.Context, manifest imagebundle.Manifest, token string) (factorynative.DistributionReceipt, error) {
	return factorynative.InstallDistribution(ctx, manifest, token)
}

func (nativeLANBackend) Discard(ctx context.Context, manifest imagebundle.Manifest, token string) error {
	return factorynative.DiscardDistribution(ctx, manifest, token)
}

func (nativeLANBackend) Register(ctx context.Context, system string, source *imagerelease.History) error {
	return factorynative.RegisterDistributionRelease(ctx, system, source)
}

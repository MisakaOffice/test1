package factorynative

import (
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func TestCaptureV0ManifestRequiresMatchingFirstInstallEnrollment(t *testing.T) {
	manifest := imagebundle.Manifest{
		Version: 1, SystemID: "win-12345678-1234-4234-8234-123456789ABC", DefaultSlot: imagebundle.SlotV0,
		V0: imagebundle.Member{
			Slot: imagebundle.SlotV0, Offset: imagebundle.Alignment, Size: 26 * mib, VirtualSize: 22 * mib, SHA256: strings.Repeat("a", 64),
			VirtualDiskID: "22345678-1234-4234-8234-123456789ABC", FileWriteGUID: "32345678-1234-4234-8234-123456789ABC", DataWriteGUID: "42345678-1234-4234-8234-123456789ABC",
		},
	}
	if err := validateDistributionManifest(manifest); err != nil {
		t.Fatalf("captured V0-only wire manifest should not need release history: %v", err)
	}
	for _, system := range []string{"", "win10-ltsc"} {
		preview := previewDistribution(DistributionState{Empty: true, SystemID: system}, manifest)
		if preview.CanInstall || preview.Action != "unknown" {
			t.Fatalf("blank target %q adopted a mismatched capture: %+v", system, preview)
		}
	}
	preview := previewDistribution(DistributionState{Empty: true, SystemID: manifest.SystemID, Token: "locally-verified-target"}, manifest)
	if !preview.CanInstall || preview.Action != "full" || preview.State.V0Digest != "" {
		t.Fatalf("matching preflighted blank target should accept V0-only for staging: %+v", preview)
	}

	manifest.Version = imagebundle.Version
	manifest.V0.Offset = distributionReleaseOffset
	if err := validateDistributionManifest(manifest); err == nil {
		t.Fatal("a V0-only capture cannot masquerade as a versioned release")
	}
}

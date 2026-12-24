package factorynative

import (
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
)

func TestRolledBackPortableBundleIsNotALanRelease(t *testing.T) {
	base := imagebundle.Member{Slot: imagebundle.SlotV0, Offset: distributionReleaseOffset, Size: 4 * mib, VirtualSize: 8 * mib, SHA256: strings.Repeat("a", 64), VirtualDiskID: "22345678-1234-4234-8234-123456789ABC", FileWriteGUID: "32345678-1234-4234-8234-123456789ABC", DataWriteGUID: "42345678-1234-4234-8234-123456789ABC"}
	child := base
	child.Offset += base.Size
	child.Slot, child.SHA256, child.ParentDataGUID = imagebundle.SlotV1, strings.Repeat("b", 64), base.DataWriteGUID
	child.DataWriteGUID, child.FileWriteGUID = "52345678-1234-4234-8234-123456789ABC", "62345678-1234-4234-8234-123456789ABC"
	history, err := imagerelease.New("win10-ltsc", base.SHA256, strings.Repeat("1", 32), child.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	manifest := imagebundle.Manifest{Version: imagebundle.Version, SystemID: "win10-ltsc", DefaultSlot: imagebundle.SlotV0, V0: base, V1: &child, Release: &history}
	if err := validateInstanceManifest(manifest); err != nil {
		t.Fatalf("valid portable V0 default rejected: %v", err)
	}
	if err := validateDistributionManifest(manifest); err == nil {
		t.Fatal("LAN must not silently switch the default to V1")
	}
	manifest.DefaultSlot = imagebundle.SlotV1
	if err := validateDistributionManifest(manifest); err != nil {
		t.Fatal(err)
	}
	manifest.DefaultSlot = "V2"
	if err := validateInstanceManifest(manifest); err == nil {
		t.Fatal("accepted unknown default slot")
	}
	manifest.DefaultSlot = imagebundle.SlotV0
	child.ParentDataGUID = child.DataWriteGUID
	if err := validateInstanceManifest(manifest); err == nil {
		t.Fatal("accepted a broken V1 parent")
	}
}

func TestDistributionRelationRejectsDowngradesForksAndUnknownV1(t *testing.T) {
	base, first, next := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	r1, err := imagerelease.New("win10-ltsc", base, strings.Repeat("d", 32), first)
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := r1.Append(next)
	fork, _ := r1.Append(strings.Repeat("e", 64))
	for _, test := range []struct {
		name, localBase, localV1, remoteBase, remoteV1 string
		local, remote                                  *imagerelease.History
		want                                           string
	}{
		{"first install", "", "", base, next, nil, &r2, "full"},
		{"reuse V0", base, "", base, next, nil, &r2, "v1"},
		{"existing V0", base, "", base, "", nil, nil, "synced"},
		{"matching", base, next, base, next, &r2, &r2, "synced"},
		{"older", base, first, base, next, &r1, &r2, "delta"},
		{"newer", base, next, base, first, &r2, &r1, "ahead"},
		{"fork", base, next, base, strings.Repeat("e", 64), &r2, &fork, "conflict"},
		{"legacy cannot be adopted silently", base, next, base, next, nil, &r2, "unknown"},
		{"missing V1 release", "", "", base, next, nil, nil, "unknown"},
		{"cannot drop V1", base, next, base, "", &r2, nil, "ahead"},
		{"different base", strings.Repeat("f", 64), "", base, next, nil, &r2, "different-base"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, _ := distributionRelation(test.localBase, test.localV1, test.local, test.remoteBase, test.remoteV1, test.remote); got != test.want {
				t.Fatalf("relation = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDistributionTokenChangesWithTargetAndApprovedManifest(t *testing.T) {
	base := strings.Repeat("a", 64)
	state := DistributionState{SystemID: "win10-ltsc", V0Digest: base, Token: "revision-a"}
	manifest := imagebundle.Manifest{SystemID: state.SystemID, V0: imagebundle.Member{SHA256: base}}
	first := previewDistribution(state, manifest)
	if first.Action != "synced" || !first.CanInstall || len(first.Token) != 64 {
		t.Fatalf("unexpected preview: %+v", first)
	}
	state.Token = "revision-b"
	if previewDistribution(state, manifest).Token == first.Token {
		t.Fatal("replay token survived a target catalog change")
	}
	state.Token = "revision-a"
	manifest.V0.Size++
	if previewDistribution(state, manifest).Token == first.Token {
		t.Fatal("approval token survived an offer change")
	}
	state.Draft = true
	if blocked := previewDistribution(state, manifest); blocked.CanInstall || blocked.Action != "busy" {
		t.Fatalf("allowed a draft to participate: %+v", blocked)
	}
}

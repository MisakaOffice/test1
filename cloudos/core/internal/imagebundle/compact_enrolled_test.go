package imagebundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

func TestOperatorCompactedReleaseRoundTrip(t *testing.T) {
	dir := os.Getenv("CLOUDOS_COMPACT_RELEASE_FIXTURE")
	if dir == "" {
		t.Skip("requires an offline compacted V0/V1 release")
	}
	data, err := os.ReadFile(filepath.Join(dir, "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	var history imagerelease.History
	if err := json.Unmarshal(data, &history); err != nil {
		t.Fatal(err)
	}
	head, ok := history.Latest()
	if !ok {
		t.Fatal("missing release head")
	}
	options := qemuOptions(t)
	bundle := filepath.Join(dir, "release.qcow2")
	child := Source{Path: filepath.Join(dir, "published.vhdx"), SHA256: head.V1Digest}
	manifest, err := Export(t.Context(), bundle, ExportRequest{SystemID: head.SystemID, DefaultSlot: SlotV1, V0: Source{Path: filepath.Join(dir, "base.vhdx")}, V1: &child, Release: &history, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.V0.SHA256 == head.V0Digest {
		t.Fatal("fixture is not a repacked V0")
	}
	got, err := Extract(t.Context(), Source{Path: bundle}, filepath.Join(dir, "imported"), options)
	if err != nil || !sameManifest(got, manifest) {
		t.Fatalf("re-import: %v", err)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLayerCommandsAreDiscoverable(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if run([]string{"help"}, &stdout, &stderr) != 0 {
		t.Fatalf("help: %s", stdout.String())
	}
	for _, command := range []string{"layer-list", "layer-prepare", "layer-reset", "layer-publish", "layer-boot-plan", "layer-stage"} {
		if !strings.Contains(stdout.String(), `"`+command+`"`) {
			t.Errorf("missing command %s", command)
		}
	}
}

func TestLayerCommandsRejectUnsafeRequestsBeforeWriting(t *testing.T) {
	for _, args := range [][]string{
		{"layer-prepare", "--system-id", "../escape"},
		{"layer-prepare", "--system-id", "ok", "--role", "root"},
		{"layer-publish", "--system-id", "ok", "--role", "guest", "--new-version", "v2"},
		{"layer-reset", "--system-id", "ok", "--role", "guest", "--new-version", "v2"},
		{"layer-boot-plan", "--system-id", "ok", "--role", "guest", "--new-version", "v2"},
		{"layer-stage", "--system-id", "ok", "--role", "admin"},
	} {
		root := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := run(append(args, "--systems-dir", root), &stdout, &stderr)
		var reply responseEnvelope
		if json.Unmarshal(stdout.Bytes(), &reply) != nil || code != 2 || reply.OK || reply.Error == nil || reply.Error.Code != "invalid-layer-arguments" {
			t.Errorf("%v: %d %s", args, code, stdout.String())
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 0 {
			t.Fatalf("invalid request wrote to %s: %v %v", filepath.Base(root), entries, err)
		}
	}
}

func TestLayerPlanDistinguishesMissingAndInvalidInstalledFirmware(t *testing.T) {
	loader := filepath.Join(t.TempDir(), "CloudOSLayer.efi")
	const active = "r-initial-guest.qcow2"
	missing := assessLayerFirmware(t.Context(), loader, active)
	if missing.Ready || missing.Status != "firmware-not-installed" || missing.Image != active {
		t.Fatalf("missing firmware: %+v", missing)
	}
	if err := os.WriteFile(loader, []byte("not an EFI application"), 0600); err != nil {
		t.Fatal(err)
	}
	invalid := assessLayerFirmware(t.Context(), loader, active)
	if invalid.Ready || invalid.Status != "firmware-invalid" || invalid.Image != active {
		t.Fatalf("invalid firmware: %+v", invalid)
	}
}

func TestWindowsPackageCannotAuthorizeBoot(t *testing.T) {
	for _, tc := range []struct{ input, want string }{{"missing", "windows-driver-package-missing"}, {"signature_unavailable", "windows-driver-signature-unverified"}, {"signature_rejected", "windows-driver-signature-rejected"}, {"signature_verified", "windows-handoff-unverified"}, {"invalid", "windows-driver-package-invalid"}, {"unexpected", "windows-driver-inspection-failed"}} {
		plan := assessWindowsPackage(tc.input, "r-initial-guest.qcow2")
		if plan.Ready || plan.Status != tc.want || plan.Image != "r-initial-guest.qcow2" || plan.Reason == "" {
			t.Fatalf("%s: %+v", tc.input, plan)
		}
	}
}

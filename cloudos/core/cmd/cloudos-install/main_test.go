package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/disklayout"
)

func TestCLIInstallRecognizesExplicitEraseAndUEFIFlags(t *testing.T) {
	var stdout bytes.Buffer
	err := run(t.Context(), []string{"install", "--target", "/dev/nonexistent-cloudos-test", "--source-root", "/nonexistent-cloudos-test", "--erase-existing", "--register-uefi"}, &stdout)
	if err == nil || strings.Contains(err.Error(), "flag provided but not defined") || stdout.Len() != 0 {
		t.Fatalf("expected a refused install, not unknown flags or success: stdout=%q err=%v", stdout.String(), err)
	}
}

func TestCLIFixtureWritesOnlyNewImage(t *testing.T) {
	output := filepath.Join(t.TempDir(), "single-disk.img")
	var stdout bytes.Buffer
	arguments := []string{"fixture", "--output", output, "--sector-size", "4096"}
	if err := run(t.Context(), arguments, &stdout); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Identity disklayout.Identity `json:"identity"`
		Plan     disklayout.Plan     `json:"plan"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil || response.Identity.DiskGUID == "" || response.Plan.TotalBytes != 128_000_000_000 {
		t.Fatalf("unexpected fixture response: %+v, %v", response, err)
	}
	if err := run(t.Context(), arguments, &stdout); err == nil {
		t.Fatal("replaced existing fixture")
	}
	if stat, err := os.Stat(output); err != nil || stat.Size() != 128_000_000_000 {
		t.Fatalf("unexpected fixture file: %v, %v", stat, err)
	}
}

func TestCLIPreviewDoesNotRequireDevice(t *testing.T) {
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"preview", "--total-bytes", "128000000000", "--cloud-gib", "12", "--sector-size", "4096"}, &stdout); err != nil {
		t.Fatal(err)
	}
	var plan disklayout.Plan
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil || plan.CacheSystemReserveBytes != 88<<30 {
		t.Fatalf("unexpected preview response: %+v, %v", plan, err)
	}
}

func TestCLIRejectsUnsafeArguments(t *testing.T) {
	for _, arguments := range [][]string{
		{}, {"fixture"}, {"preview", "--total-bytes", "128000000000", "--target", "/dev/sda"},
		{"inspect", "--target", "/dev/sda", "--source-root", "/source", "--apply"},
		{"install", "--target", "/dev/sda", "--source-root", "/source"},
		{"install", "--target", "/dev/sda", "--source-root", "/source", "--apply"},
	} {
		if err := run(t.Context(), arguments, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted unsafe or incomplete arguments: %v", arguments)
		}
	}
}

func TestSourceCheckRequiresOnlySource(t *testing.T) {
	for _, args := range [][]string{{"check-source"}, {"check-source", "--target", "/dev/sda"}, {"check-source", "--source-root", t.TempDir()}} {
		var output bytes.Buffer
		err := run(t.Context(), args, &output)
		if err == nil || strings.Contains(err.Error(), "unknown command") || output.Len() != 0 {
			t.Fatalf("%v: unexpected result %q %v", args, output.String(), err)
		}
	}
}

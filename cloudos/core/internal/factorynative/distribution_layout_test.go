package factorynative

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func TestDistributionScratchResumesInTransferByManifest(t *testing.T) {
	point := t.TempDir()
	manifest := imagebundle.Manifest{SystemID: "win10-ltsc"}
	slot := filepath.Join(point, "CloudOS", "Transfer", distributionManifestHash(manifest))
	created := 0
	check := func(dir *os.Root, fresh bool) error {
		if fresh {
			created++
		}
		return nil
	}
	if err := distributionScratch(point, manifest, false, check, nil); !errors.Is(err, errNoDistributionScratch) {
		t.Fatalf("read-only preview without slot: %v", err)
	}
	if err := distributionScratch(point, manifest, true, check, func(dir *os.Root, path string) error {
		if path != slot {
			t.Fatalf("slot = %q, want %q", path, slot)
		}
		return dir.WriteFile("chunks.state", []byte("partial"), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkBlankDistribution(point, check); err != nil {
		t.Fatal(err)
	}
	if err := distributionScratch(point, manifest, false, check, func(dir *os.Root, path string) error {
		data, err := dir.ReadFile("chunks.state")
		if err != nil || string(data) != "partial" || path != slot || created != 3 {
			t.Fatalf("resumed slot = %q, %q, created %d: %v", path, data, created, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	manifest.SystemID = "other"
	if err := distributionScratch(point, manifest, false, check, nil); !errors.Is(err, errNoDistributionScratch) {
		t.Fatalf("another manifest reused the journal: %v", err)
	}
}

func TestBlankDistributionAllowsOnlySeedAndTransfer(t *testing.T) {
	check := func(*os.Root, bool) error { return nil }
	for _, name := range []string{"CloudOS-LAN-Receive", "CloudOS/Boot", "CloudOS/Control/pending.json", "CloudOS/Systems/Windows-factory", "CloudOS/Transfer/foreign"} {
		t.Run(name, func(t *testing.T) {
			point := t.TempDir()
			if err := os.MkdirAll(filepath.Join(point, "CloudOS", "Control"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := checkBlankDistribution(point, check); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(point, name), 0700); err != nil {
				t.Fatal(err)
			}
			if err := checkBlankDistribution(point, check); err == nil {
				t.Fatalf("accepted unexpected entry %s", name)
			}
		})
	}
}

func TestBlankDistributionRejectsForeignSlotContents(t *testing.T) {
	point := t.TempDir()
	slot := filepath.Join(point, "CloudOS", "Transfer", strings.Repeat("1", 64))
	if err := os.MkdirAll(slot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slot, "active.vhdx"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkBlankDistribution(point, func(*os.Root, bool) error { return nil }); err == nil {
		t.Fatal("accepted foreign data in the receive slot")
	}
}

func TestDistributionScratchRejectsLinksAndFailedProtection(t *testing.T) {
	point := t.TempDir()
	manifest := imagebundle.Manifest{}
	denied := errors.New("ACL refused")
	if err := distributionScratch(point, manifest, true, func(*os.Root, bool) error { return denied }, nil); !errors.Is(err, denied) {
		t.Fatalf("ignored ACL rejection: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(point, "CloudOS", "Transfer")); err != nil {
		t.Skip(err)
	}
	check := func(*os.Root, bool) error { return nil }
	if err := distributionScratch(point, manifest, true, check, nil); err == nil || errors.Is(err, errNoDistributionScratch) {
		t.Fatalf("redirected cache treated as usable or absent: %v", err)
	}
	if err := checkBlankDistribution(point, check); err == nil {
		t.Fatal("redirected cache accepted for blank installation")
	}
}

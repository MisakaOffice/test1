package layerstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNativeReleaseWithRealQEMU(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img unavailable")
	}
	req := Request{SystemsDir: t.TempDir(), SystemID: "lab", Role: "admin", Version: "initial"}
	repo := filepath.Join(req.SystemsDir, req.SystemID)
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	view := filepath.Join(t.TempDir(), "view.raw")
	image := bytes.Repeat([]byte{0x45}, 2<<20)
	write := func() {
		if err := os.WriteFile(view, image, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if out, err := exec.Command("qemu-img", "convert", "-f", "raw", "-O", "qcow2", "--", view, filepath.Join(repo, baseName)).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	clear(image[:65536])
	image[65536] = 12
	write()
	digest := func() string { return fmt.Sprintf("%x", sha256.Sum256(image)) }
	req.NewVersion = "point"
	if _, err := PublishNative(t.Context(), req, view, digest(), false); err != nil {
		t.Fatal(err)
	}
	lookup := func(expect string) {
		t.Helper()
		err := WithPublishedImage(t.Context(), Request{SystemsDir: req.SystemsDir, SystemID: req.SystemID}, func(entry PublishedImage) error {
			if entry.Version != expect {
				return fmt.Errorf("default %s, want %s", entry.Version, expect)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	lookup("initial")
	req.NewVersion = "v2"
	if _, err := PublishNative(t.Context(), req, view, digest(), true); err != nil {
		t.Fatal(err)
	}
	lookup("v2")
	req.Version = "v2"
	req.NewVersion = "v3"
	clear(image[65536:131072])
	image[150000] = 32
	write()
	if _, err := PublishNative(t.Context(), req, view, digest(), true); err != nil {
		t.Fatal(err)
	}
	check := req
	check.NewVersion = ""
	check.Version = "v3"
	if err := WithPublishedImage(t.Context(), check, func(entry PublishedImage) error {
		var ranges []struct {
			Start  uint64 `json:"start"`
			Length uint64 `json:"length"`
			Depth  int    `json:"depth"`
		}
		mapped, err := exec.Command("qemu-img", "map", "--output=json", "--", entry.Path).Output()
		if err != nil || json.Unmarshal(mapped, &ranges) != nil {
			return fmt.Errorf("invalid map: %v", err)
		}
		inherited := false
		for _, part := range ranges {
			if part.Depth > 0 && part.Start+part.Length > 1<<20 {
				inherited = true
			}
		}
		if !inherited {
			return fmt.Errorf("identical nonzero region was duplicated in the new layer: %s", mapped)
		}
		out, err := exec.Command("qemu-img", "compare", "-f", "raw", "-F", "qcow2", "--", view, entry.Path).CombinedOutput()
		if err != nil {
			return fmt.Errorf("compare: %v %s", err, out)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	req.Version = "v3"
	req.NewVersion = "bad"
	if _, err := PublishNative(t.Context(), req, view, fmt.Sprintf("%064x", 1), true); err == nil {
		t.Fatal("accepted mismatched source digest")
	}
	lookup("v3")
	req.Role = "guest"
	if _, err := PublishNative(t.Context(), req, view, digest(), true); err == nil {
		t.Fatal("guest published")
	}
	req.Role = "admin"
	req.Version = "v3"
	for number := 4; number <= 10; number++ {
		req.NewVersion = fmt.Sprintf("v%d", number)
		if _, err := PublishNative(t.Context(), req, view, digest(), true); err != nil {
			t.Fatal(err)
		}
		req.Version = req.NewVersion
	}
	lookup("v10")
	binaryInfo, err := exec.Command("qemu-img", "info", "--output=json", "--backing-chain", "--", filepath.Join(repo, nativeImage("v10"))).Output()
	var entries []map[string]any
	if err != nil || json.Unmarshal(binaryInfo, &entries) != nil || len(entries) != 2 {
		t.Fatalf("checkpoint did not bound the chain: %s %v", binaryInfo, err)
	}
	old := check
	old.Version = "point"
	if err := WithPublishedImage(t.Context(), old, func(PublishedImage) error { return nil }); err != nil {
		t.Fatalf("old named snapshot lost after checkpoint: %v", err)
	}
}

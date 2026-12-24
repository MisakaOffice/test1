package factorynative

import (
	"errors"
	"os"
	"testing"

	"clouddesktop/cloudos/core/internal/baseline"
)

func TestVerifiedImageReuse(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	cache := versionVerifyCache{root, [32]byte{1}, "seal"}
	registered := baseline.Artifact{FileID: "76:1", ContentDigest: [32]byte{1}}
	observed := registered
	observed.QuickDigest[0] = 2
	reads := 0
	check := func() error { reads++; return nil }
	for range 3 {
		if err := cache.verify("version-3.vhdx", registered, observed, check); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 1 {
		t.Fatalf("full reads: %d", reads)
	}
	reject := func() error { return errors.New("digest mismatch") }
	changed := observed
	changed.QuickDigest[1]++
	for range 2 {
		if cache.verify("version-3.vhdx", registered, changed, reject) == nil {
			t.Fatal("accepted changed evidence")
		}
	}
	cache.generation = "new"
	if cache.verify("version-3.vhdx", registered, observed, reject) == nil {
		t.Fatal("reused across seals")
	}
	cache.generation = "seal"
	if err := root.WriteFile(verifyReceipt, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if cache.verify("version-3.vhdx", registered, observed, reject) == nil {
		t.Fatal("accepted forged receipt")
	}
}

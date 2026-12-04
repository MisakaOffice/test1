package factorynative

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

func TestVersionMarkerPolicyFailsClosedDuringPartialMigration(t *testing.T) {
	for _, test := range []struct {
		name       string
		catalogErr error
		keyErr     error
		init       bool
		wantError  bool
	}{
		{"initialize clean host", fs.ErrNotExist, fs.ErrNotExist, true, false},
		{"absent catalog and key", fs.ErrNotExist, fs.ErrNotExist, false, true},
		{"lost catalog blocks initialization", fs.ErrNotExist, nil, true, true},
		{"lost catalog blocks version operation", fs.ErrNotExist, nil, false, true},
		{"lost key blocks version operation", nil, fs.ErrNotExist, false, true},
		{"inaccessible key blocks initialization", fs.ErrNotExist, fs.ErrPermission, true, true},
		{"inaccessible catalog blocks initialization", fs.ErrPermission, fs.ErrNotExist, true, true},
		{"existing pair enters authenticated load", nil, nil, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := checkVersionMarkers(test.catalogErr, test.keyErr, test.init)
			if (err != nil) != test.wantError {
				t.Fatalf("unexpected migration verdict: %v", err)
			}
			if errors.Is(err, errBaselineUninitialized) != (!test.init && errors.Is(test.catalogErr, fs.ErrNotExist) && errors.Is(test.keyErr, fs.ErrNotExist)) {
				t.Fatalf("incorrect uninitialized classification: %v", err)
			}
		})
	}
}

func TestVersionMoveRetainsOldDiskAndRefusesOccupiedTarget(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile(activeName, []byte("old Windows writes"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(activeName)
	if err != nil {
		t.Fatal(err)
	}
	const retired = "retired-00112233445566778899aabbccddeeff.vhdx"
	if err := root.WriteFile("RETIRED-00112233445566778899AABBCCDDEEFF.VHDX", []byte("already retained"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := moveVersionFile(root, activeName, retired, info); err == nil {
		t.Fatal("replaced or aliased an existing retained disk")
	}
	if err := root.Remove("RETIRED-00112233445566778899AABBCCDDEEFF.VHDX"); err != nil {
		t.Fatal(err)
	}
	if err := moveVersionFile(root, activeName, retired, info); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(activeName); !os.IsNotExist(err) {
		t.Fatalf("old active still occupies the launch path: %v", err)
	}
	data, err := root.ReadFile(retired)
	if string(data) != "old Windows writes" || err != nil {
		t.Fatalf("retained disk changed: %q %v", data, err)
	}
}

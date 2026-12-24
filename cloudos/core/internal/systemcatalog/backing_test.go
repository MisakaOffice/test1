package systemcatalog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectPrunesLegacyActiveResetTempFiles(t *testing.T) {
	catalog := separateCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	directory := filepath.Join(catalog.BackingDir, "CloudOS", "Systems", "Windows-"+id)
	stale := filepath.Join(directory, ".active-reset-3028375313")
	if err := os.WriteFile(stale, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}

	row, err := catalog.Inspect(id)
	if err != nil || row.BootState != "assets-missing" {
		t.Fatalf("inspect with stale temp = %+v, %v", row, err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale active-reset temp was not removed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(directory, "extra"), []byte("extra"), 0600); err != nil {
		t.Fatal(err)
	}
	row, err = catalog.Inspect(id)
	if err != nil || row.BootState != "backing-invalid" {
		t.Fatalf("unexpected extra file = %+v, %v", row, err)
	}
}

func TestInspectKeepsNonRegularActiveResetEntries(t *testing.T) {
	catalog := separateCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	directory := filepath.Join(catalog.BackingDir, "CloudOS", "Systems", "Windows-"+id)
	staleDir := filepath.Join(directory, ".active-reset-1234")
	if err := os.Mkdir(staleDir, 0700); err != nil {
		t.Fatal(err)
	}

	row, err := catalog.Inspect(id)
	if err != nil || row.BootState != "backing-invalid" {
		t.Fatalf("inspect with non-regular stale entry = %+v, %v", row, err)
	}
	if _, err := os.Lstat(staleDir); err != nil {
		t.Fatalf("non-regular entry was removed: %v", err)
	}
}

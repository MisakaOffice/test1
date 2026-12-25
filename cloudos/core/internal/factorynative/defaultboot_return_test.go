package factorynative

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestWindowsDefaultBootReconcilesStaleActiveMetadata(t *testing.T) {
	dir := t.TempDir()
	catalog := systemcatalog.Catalog{
		Dir:        filepath.Join(dir, "control"),
		BackingDir: filepath.Join(dir, "pool"),
	}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(instance.DefaultSlot, files)
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "persist", verify); err != nil {
		t.Fatal(err)
	}
	row, err := catalog.Inspect(id)
	if err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(catalog.BackingDir, "CloudOS", "Systems", "Windows-"+id, activeName)
	info, err := os.Stat(active)
	if err != nil {
		t.Fatal(err)
	}
	stamp := info.ModTime().Add(time.Minute)
	if err := os.Chtimes(active, stamp, stamp); err != nil {
		t.Fatal(err)
	}

	called := false
	err = withWindowsBootFiles(t.Context(), catalog, id, verify, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		called = true
		if pool == "" || instance.InstanceID != id || files[systemcatalog.RoleActive] == nil {
			t.Fatalf("unexpected verified boot files: pool=%q instance=%q", pool, instance.InstanceID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stale active metadata blocked a verified default boot: %v", err)
	}
	if !called {
		t.Fatal("verified boot files were not provided")
	}
	updated, err := catalog.Inspect(id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.DefaultMode != row.DefaultMode || updated.DefaultSlot != row.DefaultSlot || updated.DefaultMode != "persist" {
		t.Fatalf("default boot reconciliation changed selection: before=%+v after=%+v", row, updated)
	}
}

func TestWindowsBootFilesRejectsChangedActiveAfterVerification(t *testing.T) {
	dir := t.TempDir()
	catalog := systemcatalog.Catalog{
		Dir:        filepath.Join(dir, "control"),
		BackingDir: filepath.Join(dir, "pool"),
	}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(instance.DefaultSlot, files)
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "persist", verify); err != nil {
		t.Fatal(err)
	}
	err := withWindowsBootFiles(t.Context(), catalog, id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		entry, err := verify(pool, instance, files)
		if err != nil {
			return "", err
		}
		active := files[systemcatalog.RoleActive]
		if _, err := active.WriteAt([]byte{0}, 0); err == nil {
			t.Fatal("active disk was writable")
		}
		return entry, io.EOF
	}, func(string, systemcatalog.Instance, map[systemcatalog.Role]*os.File) error {
		t.Fatal("callback ran after verification failed")
		return nil
	})
	if err == nil {
		t.Fatal("verification failure was ignored")
	}
}

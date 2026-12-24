package baseline

import (
	"errors"
	"os"
	"testing"
)

func TestLinuxStoreRejectsUntrustedCatalogPaths(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("a root-owned state directory is required")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	binding, key := Binding{"installation", "seal"}, [32]byte{1}
	if err := root.Chmod(".", 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root, binding, key); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted directory with non-private mode: %v", err)
	}
	if err := root.Chmod(".", 0700); err != nil {
		t.Fatal(err)
	}
	engine, err := Open(root, binding, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Initialize(artifact("base"), artifact("blank"), "legacy"); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod(CatalogName, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted catalog with non-private mode: %v", err)
	}
	if err := root.Chmod(CatalogName, 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link(CatalogName, "alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted multiply linked catalog: %v", err)
	}
	if err := root.Remove(CatalogName); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("alias", CatalogName); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("followed a catalog symlink: %v", err)
	}
}

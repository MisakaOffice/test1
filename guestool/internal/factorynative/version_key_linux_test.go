package factorynative

import (
	"errors"
	"os"
	"testing"
)

func TestCatalogKeyIsNeverRecreatedOverState(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := versionCatalogKey(root, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := root.WriteFile("baseline-catalog.json", []byte("unreadable old state"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := versionCatalogKey(root, true); err == nil {
		t.Fatal("replaced lost catalog key")
	}
	if _, err := root.Lstat(versionKeyName); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created key for existing state")
	}
	if os.Getuid() != 0 {
		return
	}
	if err := root.Remove("baseline-catalog.json"); err != nil {
		t.Fatal(err)
	}
	key, err := versionCatalogKey(root, true)
	if err != nil {
		t.Fatal(err)
	}
	again, err := versionCatalogKey(root, false)
	if err != nil || key != again || key == [32]byte{} {
		t.Fatal("invalid key readback", err)
	}
}

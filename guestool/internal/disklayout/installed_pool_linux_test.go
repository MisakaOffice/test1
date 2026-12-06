package disklayout

import (
	"os"
	"testing"
)

func TestStandaloneAcceptsOnlyTrustedEmptyFactoryStorage(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("checks the installer's root-owned directory contract")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("var/lib", 0755); err != nil {
		t.Fatal(err)
	}
	parent, err := root.Open("var/lib")
	if err != nil {
		t.Fatal(err)
	}
	mountID, err := linuxFileMountID(parent)
	parent.Close()
	if err != nil {
		t.Fatal(err)
	}
	const state = "var/lib/cloudos-factory-native"
	if err := requireEmptyFactoryStorage(root, mountID); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := requireEmptyFactoryStorage(root, mountID); err != nil {
		t.Fatalf("packager's empty root-owned directory must be accepted: %v", err)
	}
	if err := requireEmptyFactoryStorage(root, 0); err == nil {
		t.Fatal("accepted factory storage on a different mount")
	}
	if err := root.Chmod(state, 0777); err != nil {
		t.Fatal(err)
	}
	if err := requireEmptyFactoryStorage(root, mountID); err == nil {
		t.Fatal("accepted writable factory storage")
	}
	if err := root.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(state+"/.pending", []byte("factory state"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := requireEmptyFactoryStorage(root, mountID); err == nil {
		t.Fatal("accepted existing factory state")
	}
}

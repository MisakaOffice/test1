package linuxroot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPersistBindingRejectsChangedPublishedGeneration(t *testing.T) {
	dir := t.TempDir()
	if err := bindPersistentRoot(dir, "generation-1\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "upper"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(dir, "generation-1\n"); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(dir, "generation-2\n"); err == nil {
		t.Fatal("reused a persistent upper with a different published generation")
	}
	data, err := os.ReadFile(filepath.Join(dir, "root-binding"))
	if err != nil || string(data) != "generation-1\n" {
		t.Fatal("changed the original binding", err)
	}
}

func TestPersistBindingDoesNotAdoptUnknownWork(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "work"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(dir, "generation-1\n"); err == nil {
		t.Fatal("silently adopted existing work without a binding")
	}
	if _, err := os.Stat(filepath.Join(dir, "root-binding")); !os.IsNotExist(err) {
		t.Fatalf("created binding: %v", err)
	}
}

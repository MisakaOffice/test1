package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBlockV0RejectsRegularFilesAndSymlinks(t *testing.T) {
	root := t.TempDir()
	regular := filepath.Join(root, "regular")
	if err := os.WriteFile(regular, make([]byte, 4096), 0o400); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("/dev/null", link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{regular, link, "/dev/null"} {
		if _, file, err := openReadonlyBlock(region{Path: path, Size: 4096}); err == nil {
			_ = file.Close()
			t.Fatalf("opened non-block input %s", path)
		}
	}
}

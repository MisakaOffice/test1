package netboot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInvalidMedia(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.iso")
	if err := os.WriteFile(path, make([]byte, 50000), 0600); err != nil {
		t.Fatal(err)
	}
	if media, err := OpenMedia(path); err == nil {
		media.Close()
		t.Fatal("invalid ISO accepted")
	}
}

func TestCloudOSMedia(t *testing.T) {
	path := os.Getenv("CLOUDOS_TEST_ISO")
	if path == "" {
		t.Skip("set CLOUDOS_TEST_ISO to verify a local ISO")
	}
	media, err := OpenMedia(path)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	for _, name := range []string{"vmlinuz", "initrd.img", "filesystem.squashfs"} {
		reader, ok := media.File(name)
		if !ok || reader.Size() < 1<<20 {
			t.Fatal(name)
		}
		t.Log(name, reader.Size())
	}
	if _, ok := media.File("../boot/grub/grub.cfg"); ok {
		t.Fatal("unexpected path")
	}
}

package runtime

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestImportMediaLinuxMountFlagsAreReadOnly(t *testing.T) {
	const want = syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	if linuxImportMediaMountFlags != want {
		t.Fatalf("mount flags = %#x, want %#x", linuxImportMediaMountFlags, want)
	}
}

func TestImportMediaLinuxRejectsUnpinnedSourceTypes(t *testing.T) {
	root := t.TempDir()
	regular := filepath.Join(root, "regular")
	if err := os.WriteFile(regular, []byte("not a device"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{regular, link, root, "/dev/null"} {
		source, err := pinLinuxImportMediaDevice(ImportMediaDevice{Path: name, MajorMinor: "1:3"})
		if err == nil {
			source.Close()
			t.Errorf("accepted %q as a block device", name)
		}
	}
}

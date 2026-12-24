package linuxroot

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWritableLoopRequiresSelectedBacking(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "draft.ext4")
	other := filepath.Join(dir, "v1.ext4")
	for _, file := range []string{name, other} {
		if err := os.WriteFile(file, []byte("image"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	loop := loopInfo{Device: uint64(stat.Dev), Inode: stat.Ino}
	if !matchesWritableImage(loop, name) || matchesWritableImage(loop, other) {
		t.Fatal("loop identity mismatch")
	}
	loop.Offset = 1
	if matchesWritableImage(loop, name) {
		t.Fatal("accepted a partial image")
	}
}

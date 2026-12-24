package runtime

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestImportMediaLinuxOpensOnlyRegularImages(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "镜像 目录"), 0700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "outside.qcow2")
	image := "镜像 目录/Windows.QCOW2"
	for _, name := range []string{out, filepath.Join(root, image)} {
		if err := os.WriteFile(name, []byte("image bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(out, filepath.Join(root, "outside.qcow2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("镜像 目录", filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe.qcow2"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory.qcow2"), 0700); err != nil {
		t.Fatal(err)
	}
	rootFile, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer rootFile.Close()
	mountID, err := linuxImportMediaMountID(rootFile)
	if err != nil {
		t.Fatal(err)
	}
	volume := &linuxImportMediaVolume{root: rootFile, mountID: mountID}
	ctx := context.Background()
	var handle *os.File
	consumeErr := errors.New("copy error")
	err = consumeImportMediaFile(ctx, volume, image, func(file *os.File) error {
		handle = file
		data, err := io.ReadAll(file)
		if err != nil || string(data) != "image bytes" {
			t.Errorf("file read = %q, %v", data, err)
		}
		if _, err := file.WriteString("unexpected"); err == nil {
			t.Error("consumer received a writable file")
		}
		return consumeErr
	})
	if !errors.Is(err, consumeErr) || handle == nil {
		t.Fatalf("consume result = %v, file = %v", err, handle)
	}
	if err := handle.Close(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("file handle leaked: %v", err)
	}
	for _, name := range []string{"outside.qcow2", "linked/Windows.QCOW2", "pipe.qcow2", "directory.qcow2"} {
		err := consumeImportMediaFile(ctx, volume, name, func(*os.File) error {
			t.Errorf("unsafe image entered consumer: %q", name)
			return nil
		})
		if err == nil {
			t.Errorf("accepted %q as a regular image", name)
		}
	}
	if directory, err := volume.openDirectory("linked"); err == nil {
		directory.Close()
		t.Error("followed a symlinked directory")
	}
	listing, err := browseImportMediaVolume(ctx, volume, "")
	if err != nil || len(listing.Entries) != 2 || listing.Entries[0].Name != "directory.qcow2" || listing.Entries[1].Name != "镜像 目录" {
		t.Fatalf("unexpected root entries (symlinks, FIFO and nested image must be absent): %+v, %v", listing, err)
	}
}

func TestImportMediaLinuxDoesNotCrossMounts(t *testing.T) {
	root, err := os.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rootID, err := linuxImportMediaMountID(root)
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.Open("/proc")
	if err != nil {
		t.Skipf("separately mounted /proc unavailable: %v", err)
	}
	defer proc.Close()
	procID, err := linuxImportMediaMountID(proc)
	if err != nil || rootID == procID {
		t.Skipf("separately mounted /proc unavailable: %v", err)
	}
	volume := &linuxImportMediaVolume{root: root, mountID: rootID}
	if directory, err := volume.openDirectory("proc"); !errors.Is(err, errImportMediaUnsafePath) {
		if directory != nil {
			directory.Close()
		}
		t.Fatalf("cross-mount open: %v", err)
	}
	if _, err := volume.inspectChild(root, "proc"); !errors.Is(err, errImportMediaUnsafePath) {
		t.Fatalf("cross-mount metadata lookup: %v", err)
	}
}

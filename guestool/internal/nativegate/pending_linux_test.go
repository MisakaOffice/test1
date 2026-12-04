package nativegate

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"clouddesktop/guestool/internal/vhdhandoff"
)

func TestReplacePendingRefusesPublicationWithoutNTFSACL(t *testing.T) {
	cache := t.TempDir()
	control := filepath.Join(cache, "Control")
	if err := os.Mkdir(control, 0700); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(control, vhdhandoff.PendingName)
	const previous = "previous handoff"
	if err := os.WriteFile(pending, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReplacePending(cache, []byte("must not publish")); err == nil {
		t.Fatal("published a handoff without a protected NTFS ACL")
	}
	if actual, err := os.ReadFile(pending); err != nil || string(actual) != previous {
		t.Fatalf("old handoff changed after ACL failure: %q, %v", actual, err)
	}
	assertOnlyPending(t, control)
}

func TestReplacePendingNTFSACL(t *testing.T) {
	fixture := os.Getenv("CLOUDOS_TEST_HANDOFF_NTFS_ROOT")
	if fixture == "" {
		t.Skip("requires a dedicated disposable NTFS test mount")
	}
	cache, err := os.MkdirTemp(fixture, ".handoff-acl-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(cache); err != nil {
			t.Error(err)
		}
	})
	control := filepath.Join(cache, "Control")
	if err := os.Mkdir(control, 0700); err != nil {
		t.Fatal(err)
	}
	var filesystem syscall.Statfs_t
	if err := syscall.Statfs(control, &filesystem); err != nil {
		t.Fatal(err)
	}
	aclName := "system.ntfs_acl"
	if filesystem.Type == 0x7366746e {
		aclName = "system.ntfs_security"
	}
	wantACL, err := hex.DecodeString("0100049048000000540000000000000014000000" +
		"020034000200000000031400ff011f00010100000000000512000000" +
		"00031800ff011f0001020000000000052000000020020000" +
		"01010000000000051200000001020000000000052000000020020000")
	if err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(control, vhdhandoff.PendingName)
	for _, payload := range []string{"first handoff", "replacement handoff"} {
		if err := ReplacePending(cache, []byte(payload)); err != nil {
			t.Fatal(err)
		}
		if actual, err := os.ReadFile(pending); err != nil || string(actual) != payload {
			t.Fatalf("unexpected published handoff: %q, %v", actual, err)
		}
		descriptor := make([]byte, 64<<10)
		count, err := syscall.Getxattr(pending, aclName, descriptor)
		if err != nil {
			t.Fatalf("read published NTFS ACL: %v", err)
		}
		if !bytes.Equal(descriptor[:count], wantACL) {
			t.Fatalf("published ACL is not the protected SYSTEM/Administrators descriptor: %x", descriptor[:count])
		}
		assertOnlyPending(t, control)
	}
}

func assertOnlyPending(t *testing.T, control string) {
	t.Helper()
	entries, err := os.ReadDir(control)
	if err != nil || len(entries) != 1 || entries[0].Name() != vhdhandoff.PendingName {
		t.Fatalf("unexpected Control entries: %v, %v", entries, err)
	}
}

package cachelayout

import (
	"errors"
	"os"
	"testing"
)

const ubuntu = "4bb079cbba94323930dfecd5aef27430"

func oldCache(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	for _, name := range []string{Systems, "CloudOS/Boot", "CloudOS-Linux/" + ubuntu, "CloudOS-UserData", "CloudOS-LAN-Receive", "CloudOS-Linux/.lan-new"} {
		if err := root.MkdirAll(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestOfflineMovePreservesIdentityAndRollsBack(t *testing.T) {
	root := oldCache(t)
	before, err := root.Stat("CloudOS/Boot")
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("simulated BCD failure")
	for _, result := range []error{failure, nil} {
		err := Migrate(root, []string{ubuntu}, nil, func() error {
			for _, name := range []string{Factory, Systems + "/" + LinuxDir(ubuntu), UserData, Transfer, Transfer + "/.lan-new"} {
				info, err := root.Stat(name)
				if err != nil || !info.IsDir() || name == Factory && !os.SameFile(info, before) {
					t.Fatalf("bad destination %s: %v", name, err)
				}
			}
			return result
		})
		if !errors.Is(err, result) {
			t.Fatalf("unexpected result: %v", err)
		}
		if result != nil {
			after, err := root.Stat("CloudOS/Boot")
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("failed to restore original directory")
			}
		}
	}
	if _, err := root.Stat("CloudOS-Linux"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy Linux pool left behind")
	}
}

func TestOfflineMoveRefusesConflictBeforeRenaming(t *testing.T) {
	for _, conflict := range []string{Factory, Systems + "/" + LinuxDir(ubuntu), UserData, Transfer, "CloudOS-Linux/unknown", "CloudOS-Instances"} {
		root := oldCache(t)
		if err := root.Mkdir(conflict, 0700); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(root, []string{ubuntu}, nil, func() error { t.Fatal("committed conflict"); return nil }); err == nil {
			t.Fatalf("accepted %s", conflict)
		}
		if _, err := root.Stat("CloudOS/Boot"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyLinuxPartialTransfer(t *testing.T) {
	root := oldCache(t)
	if err := root.Remove("CloudOS-LAN-Receive"); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(root, []string{ubuntu}, func() error { return root.Mkdir(Transfer, 0700) }, func() error {
		_, err := root.Stat(Transfer + "/.lan-new")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRejectLinkedBootDirectory(t *testing.T) {
	root := oldCache(t)
	if err := root.Rename("CloudOS/Boot", "CloudOS/elsewhere"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("elsewhere", "CloudOS/Boot"); err != nil {
		t.Skip(err)
	}
	if err := Migrate(root, []string{ubuntu}, nil, func() error { return nil }); err == nil {
		t.Fatal("accepted linked Boot directory")
	}
}

package disklayout

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
)

func TestWindowsESPRequiresPinnedPoolAndCallback(t *testing.T) {
	var pool InstalledPool
	if pool.WithWindowsESP(t.Context(), true, func(*os.Root, io.ReaderAt, uint64, uint64) error {
		t.Fatal("called without a pinned installation")
		return nil
	}) == nil {
		t.Fatal("accepted unpinned pool")
	}
	pool.windowsESP = func(_ context.Context, _ bool, _ func(*os.Root, io.ReaderAt, uint64, uint64) error) error {
		t.Fatal("forwarded nil callback")
		return nil
	}
	if pool.WithWindowsESP(t.Context(), false, nil) == nil {
		t.Fatal("accepted nil callback")
	}
}

func TestInstalledSelectorLockAndFirmwareRecheck(t *testing.T) {
	dir := t.TempDir()
	esp, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()
	mount, err := linuxMountID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := esp.MkdirAll("EFI/debian", 0700); err != nil {
		t.Fatal(err)
	}
	const path = "EFI/debian/cloudos-linux.env"
	if err := esp.WriteFile(path, emptyLinuxEnv(), 0600); err != nil {
		t.Fatal(err)
	}
	other, err := esp.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	bootNext := errors.New("unexpected BootNext")
	called := false
	check := func() error {
		if called {
			return bootNext
		}
		return nil
	}
	err = withLockedLinuxSelector(t.Context(), esp, mount, true, check, func(env *os.File) error {
		called = true
		if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("missing exclusive selector lock: %v", err)
		}
		return nil
	})
	if !errors.Is(err, bootNext) {
		t.Fatalf("missing post-callback firmware check: %v", err)
	}
	called = false
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	reject := func(*os.File) error {
		t.Fatal("accepted unsafe selector")
		return nil
	}
	if err := withLockedLinuxSelector(t.Context(), esp, mount, false, check, reject); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("expected lock contention: %v", err)
	}
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := withLockedLinuxSelector(t.Context(), esp, mount+1, false, check, reject); err == nil {
		t.Fatal("accepted wrong selector mount")
	}
	if err := withLockedLinuxSelector(t.Context(), esp, mount, true, check, func(*os.File) error {
		if err := esp.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := esp.WriteFile(path, emptyLinuxEnv(), 0600); err != nil {
			t.Fatal(err)
		}
		return nil
	}); err == nil {
		t.Fatal("accepted replacement of locked selector")
	}
	if err := withLockedLinuxSelector(t.Context(), esp, mount, true, check, func(env *os.File) error {
		_, err := env.WriteAt([]byte("armed"), 0)
		return err
	}); err != nil {
		t.Fatalf("Linux must still be able to arm the selector: %v", err)
	}
	if err := withLockedLinuxSelector(t.Context(), esp, mount, false, check, reject); err == nil {
		t.Fatal("accepted occupied selector")
	}
}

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

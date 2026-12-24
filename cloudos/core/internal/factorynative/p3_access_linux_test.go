package factorynative

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestLinuxLANPoolPinnedWhileLocked(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	other, err := os.Open(dir.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	stop := errors.New("callback")
	err = withPinnedP3(dir, func(_ *os.Root, path string) error {
		if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal("pool not locked", err)
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := root.Mkdir("new-instance", 0700); err != nil {
			t.Fatal(err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

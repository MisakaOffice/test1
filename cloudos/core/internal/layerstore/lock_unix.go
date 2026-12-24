//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || illumos

package layerstore

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func lockStore(root *os.Root, readOnly bool) (func() error, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_EX | syscall.LOCK_NB
	if readOnly {
		mode = syscall.LOCK_SH | syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(int(dir.Fd()), mode)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		dir.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, fmt.Errorf("lock layer store directory: %w", err)
	}
	return dir.Close, nil
}

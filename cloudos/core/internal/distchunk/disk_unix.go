//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || illumos

package distchunk

import (
	"errors"
	"os"
	"syscall"
)

func lockJournal(file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrReceiverBusy
		}
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func syncDirectory(dir *os.File) error { return dir.Sync() }

func requireSingleLink(_ *os.File, info os.FileInfo) error {
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
		return errors.New("staging file must have exactly one directory link")
	}
	return nil
}

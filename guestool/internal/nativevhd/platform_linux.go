package nativevhd

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"syscall"
)

func plain(info fs.FileInfo) bool { return info.Mode()&os.ModeSymlink == 0 }

func requireLocalVolume(string) error { return nil }

func sameVolume(root *os.Root, file *os.File) error {
	dirInfo, err := root.Stat(".")
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if dirInfo.Sys().(*syscall.Stat_t).Dev != info.Sys().(*syscall.Stat_t).Dev {
		return fmt.Errorf("%q %w", file.Name(), errCrossVolume)
	}
	return nil
}

func properties(_ *os.File, info fs.FileInfo) (fileProperties, error) {
	stat := info.Sys().(*syscall.Stat_t)
	return fileProperties{links: uint64(stat.Nlink), allocated: uint64(stat.Blocks) * 512}, nil
}

func clearSparse(*os.File) error { return nil }

func makeRemovable(*os.Root, string) error { return nil }

func sealFile(root *os.Root, name string) error {
	file, _, err := openRegular(root, name, os.O_RDONLY, 1)
	if err != nil {
		return err
	}
	defer file.Close()
	err = file.Chmod(0o444)
	if errors.Is(err, syscall.EOPNOTSUPP) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Sync()
}

func lockFile(file *os.File, write bool) error {
	flags := syscall.LOCK_NB | syscall.LOCK_SH
	if write {
		flags = syscall.LOCK_NB | syscall.LOCK_EX
	}
	for {
		err := syscall.Flock(int(file.Fd()), flags)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrBusy
		}
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func freeSpace(root *os.Root) (uint64, error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var stat syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &stat); err != nil {
		return 0, err
	}
	blockSize := uint64(stat.Frsize)
	if blockSize == 0 {
		blockSize = uint64(stat.Bsize)
	}
	if blockSize == 0 || stat.Bavail > math.MaxUint64/blockSize {
		return 0, errors.New("invalid filesystem capacity")
	}
	return stat.Bavail * blockSize, nil
}

func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

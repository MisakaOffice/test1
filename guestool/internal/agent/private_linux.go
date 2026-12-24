package agent

import (
	"os"
	"syscall"
)

func machineUUID() (string, error) {
	data, err := os.ReadFile("/sys/class/dmi/id/product_uuid")
	return string(data), err
}

func localPath(string) bool { return true }

func linked(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

func protected(file *os.File, directory bool) bool {
	info, err := file.Stat()
	if err != nil || info.IsDir() != directory || info.Mode().Perm()&0077 != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && (directory || info.Mode().IsRegular() && stat.Nlink == 1)
}

func syncState(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func lockState(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

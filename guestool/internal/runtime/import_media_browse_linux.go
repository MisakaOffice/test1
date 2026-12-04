package runtime

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const (
	linuxImportMediaOPath  = 0x200000
	linuxImportMediaAtCWD  = -100
	linuxImportMediaReadFD = syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NONBLOCK
	linuxImportMediaPathFD = linuxImportMediaOPath | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
)

type linuxImportMediaVolume struct {
	root    *os.File
	mountID string
}

func (volume *linuxImportMediaVolume) Close() error {
	return volume.root.Close()
}

func (volume *linuxImportMediaVolume) openDirectory(relative string) (*os.File, error) {
	if relative == "" {
		return openLinuxImportMediaAt(int(volume.root.Fd()), ".", linuxImportMediaReadFD|syscall.O_NOFOLLOW|syscall.O_DIRECTORY)
	}
	directory, err := volume.openPath(relative, syscall.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	return reopenLinuxImportMediaFD(directory, relative, syscall.O_DIRECTORY)
}

func (volume *linuxImportMediaVolume) openImage(relative string) (*os.File, error) {
	image, err := volume.openPath(relative, 0)
	if err != nil {
		return nil, err
	}
	defer image.Close()
	info, err := image.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("image is not a regular file")
	}
	return reopenLinuxImportMediaFD(image, relative, 0)
}

func (volume *linuxImportMediaVolume) inspectChild(directory *os.File, name string) (os.FileInfo, error) {
	if !validImportMediaPath(name) || strings.Contains(name, "/") {
		return nil, errImportMediaUnsafePath
	}
	entry, err := volume.openComponent(directory, name, 0)
	if err != nil {
		return nil, err
	}
	defer entry.Close()
	return entry.Stat()
}

func (volume *linuxImportMediaVolume) openPath(relative string, finalFlags int) (*os.File, error) {
	if !validImportMediaPath(relative) {
		return nil, errImportMediaUnsafePath
	}
	parent := volume.root
	for {
		name, tail, more := strings.Cut(relative, "/")
		flags := finalFlags
		if more {
			flags = syscall.O_DIRECTORY
		}
		child, err := volume.openComponent(parent, name, flags)
		if parent != volume.root {
			parent.Close()
		}
		if err != nil || !more {
			return child, err
		}
		parent, relative = child, tail
	}
}

func (volume *linuxImportMediaVolume) openComponent(parent *os.File, name string, flags int) (*os.File, error) {
	child, err := openLinuxImportMediaAt(int(parent.Fd()), name, linuxImportMediaPathFD|flags)
	if err != nil {
		return nil, err
	}
	mountID, err := linuxImportMediaMountID(child)
	if err == nil && mountID != volume.mountID {
		err = errImportMediaUnsafePath
	}
	if err != nil {
		child.Close()
		return nil, err
	}
	return child, nil
}

func openLinuxImportMediaAt(parent int, name string, flags int) (*os.File, error) {
	fd, err := syscall.Openat(parent, name, flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func reopenLinuxImportMediaFD(pinned *os.File, name string, flags int) (*os.File, error) {
	fd, err := syscall.Open("/proc/self/fd/"+strconv.FormatUint(uint64(pinned.Fd()), 10), linuxImportMediaReadFD|flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func linuxImportMediaMountID(file *os.File) (string, error) {
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", file.Fd()))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(info), "\n") {
		if value, found := strings.CutPrefix(line, "mnt_id:"); found && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value), nil
		}
	}
	return "", errors.New("missing Linux mount ID")
}

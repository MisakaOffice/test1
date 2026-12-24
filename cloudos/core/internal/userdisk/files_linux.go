package userdisk

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	openDirectory = syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NOFOLLOW | syscall.O_DIRECTORY
	linuxOPath    = 0x200000
	ntfsMagic     = 0x7366746e
	fuseMagic     = 0x65735546
	extMagic      = 0xef53
)

func fdPath(file *os.File) string { return fmt.Sprintf("/proc/self/fd/%d", file.Fd()) }

func openAt(parent *os.File, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := syscall.Openat(int(parent.Fd()), name, flags, mode)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

func absoluteDirectory(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return nil, errors.New("personal disk roots must be clean absolute directories below /")
	}
	fd, err := syscall.Open("/", openDirectory, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), "/")
	for name := range strings.SplitSeq(path[1:], "/") {
		child, err := openAt(dir, name, openDirectory, 0)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = child
	}
	return dir, nil
}

func mountID(file *os.File) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", file.Fd()))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id), nil
		}
	}
	return "", errors.New("mount ID unavailable")
}

func requireMount(file *os.File, expected string) error {
	id, err := mountID(file)
	if err != nil {
		return err
	}
	if id != expected {
		return fmt.Errorf("%q crosses a mount boundary", file.Name())
	}
	return nil
}

func filesystemMount(expected string) (mountPoint, root, filesystem, source string, err error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", "", "", "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != expected {
			continue
		}
		_, tail, found := strings.Cut(line, " - ")
		kind := strings.Fields(tail)
		if found && len(fields) >= 6 && len(kind) >= 3 {
			unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
			return unescape.Replace(fields[4]), unescape.Replace(fields[3]), kind[0], unescape.Replace(kind[1]), nil
		}
		break
	}
	return "", "", "", "", errors.New("unable to identify personal disk filesystem mount")
}

func requireNTFSAttributes(file *os.File) error {
	var attributes [4]byte
	count, err := syscall.Getxattr(fdPath(file), "system.ntfs_attrib_be", attributes[:])
	if err != nil {
		return fmt.Errorf("read NTFS attributes for %q: %w", file.Name(), err)
	}
	const forbidden = 0x400 | 0x800 | 0x1000 | 0x4000
	if count != len(attributes) || binary.BigEndian.Uint32(attributes[:])&forbidden != 0 {
		return fmt.Errorf("%q has unsafe NTFS attributes (reparse, compressed, encrypted or offline)", file.Name())
	}
	return nil
}

func filesystemInfo(file *os.File) (syscall.Statfs_t, error) {
	var stat syscall.Statfs_t
	err := syscall.Fstatfs(int(file.Fd()), &stat)
	return stat, err
}

func physicalFree(file *os.File) (int64, error) {
	stat, err := filesystemInfo(file)
	if err != nil {
		return 0, err
	}
	allocationUnit := int64(stat.Frsize)
	if allocationUnit == 0 {
		allocationUnit = int64(stat.Bsize)
	}
	if allocationUnit <= 0 || stat.Bavail > uint64(math.MaxInt64/allocationUnit) {
		return 0, errors.New("invalid host filesystem capacity")
	}
	return int64(stat.Bavail) * allocationUnit, nil
}

func lockRegistry(dir *os.File, write bool) error {
	flags := syscall.LOCK_SH | syscall.LOCK_NB
	if write {
		flags = syscall.LOCK_EX | syscall.LOCK_NB
	}
	for {
		err := syscall.Flock(int(dir.Fd()), flags)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrBusy
		}
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func privateFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%q must be private and owned by the runtime UID", file.Name())
	}
	return nil
}

func directoryNames(dir *os.File) ([]string, error) {
	reader, err := openAt(dir, ".", openDirectory, 0)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return reader.Readdirnames(-1)
}

func canonicalChild(dir *os.File, name string) (bool, error) {
	names, err := directoryNames(dir)
	if err != nil {
		return false, err
	}
	found := false
	for _, current := range names {
		if current == name {
			found = true
		} else if strings.EqualFold(strings.TrimRight(current, " ."), name) {
			return false, fmt.Errorf("noncanonical existing path %q conflicts with %q", current, name)
		}
	}
	return found, nil
}

func samePinnedFile(expected, actual *os.File) error {
	wanted, err := expected.Stat()
	if err != nil {
		return err
	}
	current, err := actual.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(wanted, current) {
		return fmt.Errorf("%q changed during the personal disk operation", actual.Name())
	}
	return nil
}

func cacheChild(parent *os.File, name, mount string, fixture, create bool) (*os.File, error) {
	found, err := canonicalChild(parent, name)
	if err != nil {
		return nil, err
	}
	child, err := openAt(parent, name, openDirectory, 0)
	if create && !found && errors.Is(err, fs.ErrNotExist) {
		if err = syscall.Mkdirat(int(parent.Fd()), name, 0o700); err != nil {
			return nil, err
		}
		found = true
		if err = parent.Sync(); err != nil {
			return nil, err
		}
		child, err = openAt(parent, name, openDirectory, 0)
	}
	if err != nil {
		if found && errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%q disappeared during inspection", name)
		}
		return nil, err
	}
	if !found {
		child.Close()
		return nil, fmt.Errorf("%q is an alias or changed while opening", name)
	}
	if err = requireMount(child, mount); err == nil && !fixture {
		err = requireNTFSAttributes(child)
	}
	if err == nil {
		err = privateFile(child)
	}
	if err != nil {
		child.Close()
		return nil, err
	}
	return child, nil
}

func pinnedRegular(dir *os.File, name, mount string, ntfs bool) (*os.File, error) {
	pin, err := openAt(dir, name, linuxOPath|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	info, err := pin.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, fmt.Errorf("%q is not a single-link regular file", name)
	}
	if err := requireMount(pin, mount); err != nil {
		return nil, err
	}
	if ntfs {
		if err := requireNTFSAttributes(pin); err != nil {
			return nil, err
		}
	}
	fd, err := syscall.Open(fdPath(pin), syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	if err := privateFile(file); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

type stagedFile struct {
	*os.File
	dir  *os.File
	name string
}

func stage(dir *os.File, extension string) (*stagedFile, error) {
	id, err := vhdx.NewGUID()
	if err != nil {
		return nil, err
	}
	name := ".stage-" + lowerGUID(id) + extension
	file, err := openAt(dir, name, syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_CREAT|syscall.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &stagedFile{File: file, dir: dir, name: name}, nil
}

func (file *stagedFile) cleanup() error {
	err := file.unlink(file.name)
	return errors.Join(err, file.Close())
}

func (file *stagedFile) unlink(name string) error {
	if name == "" {
		return nil
	}
	info, err := os.Lstat(fdPath(file.dir) + "/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	wanted, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, wanted) || !info.Mode().IsRegular() {
		return fmt.Errorf("refuse to remove replaced transaction file %q", name)
	}
	return syscall.Unlinkat(int(file.dir.Fd()), name)
}

func (file *stagedFile) publish(name string) (bool, error) {
	directory := fdPath(file.dir) + "/"
	current, err := os.Lstat(directory + file.name)
	if err != nil {
		return false, err
	}
	wanted, err := file.Stat()
	if err != nil {
		return false, err
	}
	if !current.Mode().IsRegular() || !os.SameFile(current, wanted) || current.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, fmt.Errorf("unsafe transaction file %q", file.name)
	}
	if err := os.Link(directory+file.name, directory+name); err != nil {
		return false, err
	}
	if err := file.unlink(file.name); err != nil {
		return true, err
	}
	file.name = ""
	return true, file.dir.Sync()
}

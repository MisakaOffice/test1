package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	efivarFSMagic   = 0xde5e81e4
	fsIOCGetFlags   = 0x80086601
	fsIOCSetFlags   = 0x40086602
	fsImmutableFlag = 0x10

	nativeLockTimeout        = 10 * time.Second
	nativePrewarmLockTimeout = 30 * time.Second
	nativeLockPoll           = 25 * time.Millisecond
)

func Run(ctx context.Context, mode string) (Result, error) {
	if !ValidVerb(mode) {
		return Result{}, errors.New("expected one of status, keep, restore, seal")
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return Result{}, errors.New("factory-native requires root")
	}
	registered, err := loadProfile()
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", profilePath, err)
	}
	host := linuxHost{registered: registered}
	workflow := func() (Result, error) {
		if err := requireNoBlankIntent(); err != nil {
			return Result{}, err
		}
		if mode != "status" {
			state, err := host.identify(ctx)
			if err != nil {
				return Result{}, err
			}
			if err := legacyVersionGuard(state.disk); err != nil {
				return Result{}, err
			}
		}
		return runWorkflow(ctx, mode, registered, actions{
			identify: host.identify, inspectESP: host.inspectESP, inspect: host.inspectCache, replace: host.restoreCache,
			schedule: host.schedule, seal: host.sealCache, statusSeal: host.statusSeal,
		})
	}
	if mode == "status" {
		return workflow()
	}
	return withNativeLock(registered, workflow)
}

func withNativeLock[T any](registered profile, workflow func() (T, error)) (T, error) {
	var empty T
	if err := checkMachine(registered); err != nil {
		return empty, err
	}
	lock, err := acquireLock()
	if err != nil {
		return empty, err
	}
	type outcome struct {
		result T
		err    error
	}
	response := make(chan outcome)
	go func() {
		runtime.LockOSThread()
		if err := syscall.Unshare(syscall.CLONE_NEWNS); err != nil {
			response <- outcome{err: fmt.Errorf("private mount namespace: %w", err)}
			return
		}
		if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
			response <- outcome{err: fmt.Errorf("make namespace mounts private: %w", err)}
			return
		}
		result, err := workflow()
		response <- outcome{result, err}
	}()
	finished := <-response
	return finished.result, errors.Join(finished.err, lock.Close())
}

func rootOwned(info os.FileInfo, directory bool) bool {
	if info == nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && info.Mode().Perm()&0022 == 0 &&
		(directory && info.IsDir() || !directory && info.Mode().IsRegular() && stat.Nlink == 1 && info.Mode().Perm()&0077 == 0)
}

func openTrustedDir(path string) (*os.File, error) {
	current, err := os.OpenFile("/", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	for _, component := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if info, err := current.Stat(); err != nil || !rootOwned(info, true) {
			return nil, errors.Join(fmt.Errorf("untrusted root-owned directory in %s: %v", path, err), current.Close())
		}
		fd, err := syscall.Openat(int(current.Fd()), component, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		closeErr := current.Close()
		if err != nil {
			return nil, errors.Join(err, closeErr)
		}
		current = os.NewFile(uintptr(fd), component)
		if closeErr != nil {
			return nil, errors.Join(closeErr, current.Close())
		}
	}
	if info, err := current.Stat(); err != nil || !rootOwned(info, true) {
		return nil, errors.Join(fmt.Errorf("untrusted root-owned directory %s: %v", path, err), current.Close())
	}
	return current, nil
}

func loadProfile() (profile, error) {
	parent, err := openTrustedDir(filepath.Dir(profilePath))
	if err != nil {
		return profile{}, err
	}
	defer parent.Close()
	fd, err := syscall.Openat(int(parent.Fd()), filepath.Base(profilePath), syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return profile{}, err
	}
	file := os.NewFile(uintptr(fd), profilePath)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !rootOwned(info, false) || (info.Mode().Perm() != 0600 && info.Mode().Perm() != 0400) || info.Size() < 2 || info.Size() > 8192 {
		return profile{}, fmt.Errorf("must be a bounded single-link regular file, root owned and mode 0600 or 0400: %v", err)
	}
	data, err := fileBound(file, 8192)
	if err != nil {
		return profile{}, err
	}
	return parseProfile(data)
}

func acquireLock() (*os.File, error) {
	if prewarmProcess() {
		if err := markPrewarmActive(); err != nil {
			return nil, fmt.Errorf("cannot mark prewarm active: %w", err)
		}
	}
	lock, err := acquireNativeLock(tryAcquireLock, prewarmProcess, prewarmActive, requestPrewarmYield, nativeLockWait(prewarmActive()))
	if err != nil {
		return nil, err
	}
	clearPrewarmYield(PrewarmYieldPath, os.Getpid())
	return lock, nil
}

// nativeLockWait bounds how long a foreground operation waits for the lock.
// While prewarm is preparing a Windows boot it yields on request, so the wait
// must outlast the time prewarm needs to notice the request and unwind.
func nativeLockWait(active bool) time.Duration {
	if active {
		return nativePrewarmLockTimeout
	}
	return nativeLockTimeout
}

func acquireNativeLock(try func() (*os.File, error), isPrewarm, active func() bool, yield func() error, timeout time.Duration) (*os.File, error) {
	deadline := time.Now().Add(timeout)
	for {
		file, err := try()
		if err == nil {
			return file, nil
		}
		if isPrewarm() || !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		if active() {
			if writeErr := yield(); writeErr != nil {
				return nil, errors.Join(err, writeErr)
			}
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		time.Sleep(nativeLockPoll)
	}
}

func tryAcquireLock() (*os.File, error) {
	dir, err := openTrustedDir("/run")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := syscall.Openat(int(dir.Fd()), "cloudos-factory-native.lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "factory-native lock")
	info, err := file.Stat()
	if err != nil || !rootOwned(info, false) {
		return nil, errors.Join(errors.New("invalid factory-native lock file"), err, file.Close())
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("cannot lock factory-native (another operation may be running): %w", err), file.Close())
	}
	return file, nil
}

type linuxEFI struct{}

func checkEFIFS() error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(efiDirectory, &fs); err != nil || uint64(fs.Type) != efivarFSMagic {
		return fmt.Errorf("real efivarfs is required at %s: %v", efiDirectory, err)
	}
	return nil
}

func (linuxEFI) read(name string) ([]byte, error) {
	file, err := os.OpenFile(filepath.Join(efiDirectory, name+globalEFI), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var data [65<<10 + 1]byte
	count, err := file.Read(data[:])
	if err != nil || count < 4 || count == len(data) {
		return nil, fmt.Errorf("incomplete EFI variable %s: %v", name, err)
	}
	attributes := le.Uint32(data[:])
	if attributes != 7 && !(name == "BootCurrent" && attributes == 6) {
		return nil, fmt.Errorf("unsupported %s EFI attributes %#x", name, attributes)
	}
	return data[4:count], nil
}

func (linuxEFI) names() ([]string, error) {
	entries, err := os.ReadDir(efiDirectory)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), globalEFI); ok {
			names = append(names, name)
		}
	}
	return names, nil
}

func (linuxEFI) createNext(number uint16) error {
	file, err := os.OpenFile(filepath.Join(efiDirectory, "BootNext"+globalEFI), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	data := le.AppendUint16(le.AppendUint32(nil, 7), number)
	count, err := file.Write(data)
	if err == nil && count != len(data) {
		err = io.ErrShortWrite
	}
	return errors.Join(err, file.Close())
}

func (linuxEFI) createVendor(name, guid string, data []byte) error {
	file, err := os.OpenFile(filepath.Join(efiDirectory, name+"-"+guid), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	payload := append(le.AppendUint32(nil, 7), data...)
	count, err := file.Write(payload)
	if err == nil && count != len(payload) {
		err = io.ErrShortWrite
	}
	return errors.Join(err, file.Close())
}

func (linuxEFI) deleteVendor(name, guid string) error {
	path := filepath.Join(efiDirectory, name+"-"+guid)
	if _, err := clearImmutableFlags(path); err != nil {
		return err
	}
	return os.Remove(path)
}

func (linuxEFI) bootMenuTimeout() (uint16, error) {
	data, err := (linuxEFI{}).read("Timeout")
	if err != nil {
		return 0, err
	}
	if len(data) != 2 {
		return 0, fmt.Errorf("invalid UEFI Timeout length %d", len(data))
	}
	return le.Uint16(data), nil
}

func (linuxEFI) setBootMenuTimeout(value uint16) error {
	path := filepath.Join(efiDirectory, "Timeout"+globalEFI)
	flags, err := clearImmutableFlags(path)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return errors.Join(err, restoreImmutableFlags(path, flags))
	}
	payload := le.AppendUint16(le.AppendUint32(nil, 7), value)
	count, writeErr := file.Write(payload)
	if writeErr == nil && count != len(payload) {
		writeErr = io.ErrShortWrite
	}
	return errors.Join(writeErr, file.Close(), restoreImmutableFlags(path, flags))
}

func clearImmutable(path string) error {
	_, err := clearImmutableFlags(path)
	return err
}

func clearImmutableFlags(path string) (int, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	var flags int
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), fsIOCGetFlags, uintptr(unsafe.Pointer(&flags))); errno != 0 {
		return 0, fmt.Errorf("read %s attributes: %w", path, errno)
	}
	original := flags
	if flags&fsImmutableFlag == 0 {
		return original, nil
	}
	flags &^= fsImmutableFlag
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), fsIOCSetFlags, uintptr(unsafe.Pointer(&flags))); errno != 0 {
		return 0, fmt.Errorf("clear immutable %s: %w", path, errno)
	}
	return original, nil
}

func restoreImmutableFlags(path string, flags int) error {
	if flags&fsImmutableFlag == 0 {
		return nil
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	var current int
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), fsIOCGetFlags, uintptr(unsafe.Pointer(&current))); errno != 0 {
		return fmt.Errorf("read %s attributes: %w", path, errno)
	}
	if current&fsImmutableFlag != 0 {
		return nil
	}
	current |= fsImmutableFlag
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), fsIOCSetFlags, uintptr(unsafe.Pointer(&current))); errno != 0 {
		return fmt.Errorf("restore immutable %s: %w", path, errno)
	}
	return nil
}

type linuxHost struct{ registered profile }

func (host linuxHost) identify(ctx context.Context) (identity, error) {
	if err := checkMachine(host.registered); err != nil {
		return identity{}, err
	}
	disk, err := findDisk(ctx, host.registered)
	if err != nil {
		return identity{}, err
	}
	if err := checkEFIFS(); err != nil {
		return identity{}, err
	}
	boot, err := inspectFirmware(linuxEFI{}, disk.table.parts[0])
	if err != nil {
		return identity{}, err
	}
	if boot.cloud.name == "" || disk.installed && le.Uint16(boot.current) != boot.cloud.num {
		return identity{}, errors.New("registered CloudOS ESP loader must be first in BootOrder and, for installed CloudOS, be BootCurrent")
	}
	busy, err := cacheBusy(disk.parts[3])
	return identity{disk: disk, firmware: boot, windowsBoot: boot.windows.num, next: boot.next, cacheBusy: busy}, err
}

func (host linuxHost) recheck(ctx context.Context, expected identity) error {
	current, err := loadProfile()
	if err != nil || current != host.registered {
		return fmt.Errorf("factory registration changed or could not be read: %v", err)
	}
	state, err := host.identify(ctx)
	if err != nil {
		return err
	}
	if state.cacheBusy || state.next != nil || !sameBoot(state.firmware, expected.firmware) || !sameDisk(state.disk, expected.disk) {
		return errors.New("deployment disk, firmware or mount state changed; refusing handoff")
	}
	return nil
}

func (host linuxHost) schedule(ctx context.Context, expected identity) error {
	if err := host.recheck(ctx, expected); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return scheduleFirmware(linuxEFI{}, expected.disk.table.parts[0], expected.firmware)
}

package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

const (
	nbdSetSock    = 0xab00
	nbdSetBlock   = 0xab01
	nbdDoIt       = 0xab03
	nbdClearSock  = 0xab04
	nbdSetBlocks  = 0xab07
	nbdDisconnect = 0xab08
	nbdSetTimeout = 0xab09
	nbdSetFlags   = 0xab0a
	nbdReadOnly   = 3
)

func ioctl(file *os.File, command, argument uintptr) error {
	_, _, code := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), command, argument)
	runtime.KeepAlive(file)
	if code != 0 {
		return code
	}
	return nil
}

func freeNBD(ctx context.Context) (blockPartition, *os.File, error) {
	if _, err := os.Stat("/sys/module/nbd"); errors.Is(err, fs.ErrNotExist) {
		if _, err := runTool(ctx, "/usr/sbin/modprobe", 4096, "nbd", "nbds_max=4", "max_part=0"); err != nil {
			return blockPartition{}, nil, err
		}
	} else if err != nil {
		return blockPartition{}, nil, err
	}
	for attempt := 0; attempt < 40; attempt++ {
		entries, err := os.ReadDir("/sys/block")
		if err != nil {
			return blockPartition{}, nil, err
		}
		for _, entry := range entries {
			if !nbdName.MatchString(entry.Name()) {
				continue
			}
			sys := filepath.Join("/sys/block", entry.Name())
			size, sizeErr := readText(sys + "/size")
			_, pidErr := os.Stat(sys + "/pid")
			dev, devErr := readText(sys + "/dev")
			if sizeErr != nil || size != "0" || !errors.Is(pidErr, fs.ErrNotExist) || devErr != nil {
				continue
			}
			path := filepath.Join("/dev", entry.Name())
			file, err := openBlock(path, dev, syscall.O_EXCL)
			if err == nil {
				return blockPartition{path, dev, sys}, file, nil
			}
		}
		select {
		case <-ctx.Done():
			return blockPartition{}, nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return blockPartition{}, nil, errors.New("no safely available kernel NBD slot")
}

func withReadOnlyNBD(ctx context.Context, view *io.SectionReader, sector uint64, check func(string) error) error {
	for attempt := 0; attempt < 4; attempt++ {
		busy := false
		if err := attachReadOnlyNBD(ctx, view, sector, check, &busy); err != nil || !busy {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("start kernel read-only NBD: %w", syscall.EBUSY)
}

func attachReadOnlyNBD(ctx context.Context, view *io.SectionReader, sector uint64, check func(string) error, busy *bool) (result error) {
	if (sector != 512 && sector != 4096) || view.Size() <= 0 || uint64(view.Size())%sector != 0 {
		return errors.New("invalid inner NTFS section geometry")
	}
	part, file, err := freeNBD(ctx)
	if err != nil {
		return err
	}
	configured := false
	defer func() {
		result = errors.Join(result, file.Close())
		if configured {
			result = errors.Join(result, waitNBDRelease(part.sys, 2*time.Second))
		}
	}()
	sockets, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	client, server := os.NewFile(uintptr(sockets[0]), "kernel-nbd"), os.NewFile(uintptr(sockets[1]), "factory-read-only-nbd")
	defer client.Close()
	defer server.Close()
	serving := make(chan error, 1)
	go func() {
		err := serveReadOnly(server, server, view)
		_ = syscall.Shutdown(sockets[1], syscall.SHUT_RDWR)
		serving <- err
	}()
	defer func() {
		_ = syscall.Shutdown(sockets[1], syscall.SHUT_RDWR)
		select {
		case err := <-serving:
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
				result = errors.Join(result, err)
			}
		case <-time.After(5 * time.Second):
			result = errors.Join(result, errors.New("read-only NBD server did not stop"))
		}
	}()
	setup, finished := make(chan error, 1), make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := ioctl(file, nbdSetSock, client.Fd()); err != nil {
			setup <- err
			return
		}
		for _, setting := range [][2]uintptr{{nbdSetBlock, uintptr(sector)}, {nbdSetBlocks, uintptr(uint64(view.Size()) / sector)}, {nbdSetTimeout, 15}, {nbdSetFlags, nbdReadOnly}} {
			if err := ioctl(file, setting[0], setting[1]); err != nil {
				setup <- errors.Join(err, ioctl(file, nbdClearSock, 0))
				return
			}
		}
		setup <- nil
		finished <- ioctl(file, nbdDoIt, 0)
	}()
	if err := <-setup; err != nil {
		return fmt.Errorf("configure kernel read-only NBD: %w", err)
	}
	configured = true
	var driverDone bool
	defer func() {
		if !driverDone {
			if err := ioctl(file, nbdDisconnect, 0); err != nil {
				result = errors.Join(result, fmt.Errorf("disconnect %s: %w", part.path, err))
				_ = syscall.Shutdown(sockets[1], syscall.SHUT_RDWR)
			}
			select {
			case err := <-finished:
				if err != nil {
					result = errors.Join(result, fmt.Errorf("finish %s: %w", part.path, err))
				}
			case <-time.After(8 * time.Second):
				result = errors.Join(result, errors.New("NBD_DO_IT did not exit"))
				return
			}
		}
		if err := ioctl(file, nbdClearSock, 0); err != nil {
			result = errors.Join(result, fmt.Errorf("clear socket for %s: %w", part.path, err))
		}
	}()
	wantSectors := strconv.FormatInt(view.Size()/512, 10)
	for attempt := 0; attempt < 120; attempt++ {
		size, sizeErr := readText(part.sys + "/size")
		ro, roErr := readText(part.sys + "/ro")
		owner, ownerErr := readText(part.sys + "/pid")
		pid, parseErr := strconv.Atoi(owner)
		if sizeErr == nil && roErr == nil && size == wantSectors && ro == "1" && ownerErr == nil && parseErr == nil && pid > 0 {
			return check(part.path)
		}
		select {
		case err := <-finished:
			driverDone = true
			if errors.Is(err, syscall.EBUSY) {
				*busy = true
				return nil
			}
			return fmt.Errorf("read-only NBD exited before publishing the exact view: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return errors.New("NBD did not publish the exact read-only inner partition")
}

func waitNBDRelease(sys string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	for {
		size, err := readText(sys + "/size")
		if err != nil {
			return fmt.Errorf("read released NBD size: %w", err)
		}
		_, owner := os.Stat(sys + "/pid")
		if owner != nil && !errors.Is(owner, fs.ErrNotExist) {
			return fmt.Errorf("read released NBD owner: %w", owner)
		}
		if size == "0" && errors.Is(owner, fs.ErrNotExist) {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("NBD did not become idle after close (sectors=%s, owner present=%t)", size, owner == nil)
		}
		time.Sleep(min(remaining, 25*time.Millisecond))
	}
}

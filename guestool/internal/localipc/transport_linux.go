package localipc

import (
	"context"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const runtimeDir = "/run/guestool"

func listen() (endpoints, error) {
	gid := 0
	if group, err := user.LookupGroup("guestool"); err == nil {
		gid, err = strconv.Atoi(group.Gid)
		if err != nil || gid < 0 {
			return endpoints{}, ErrUnavailable
		}
	} else if !errors.As(err, new(user.UnknownGroupError)) {
		return endpoints{}, err
	}
	return listenUnix(runtimeDir, gid)
}

func listenUnix(dir string, gid int) (endpoints, error) {
	if os.Geteuid() != 0 {
		return endpoints{}, os.ErrPermission
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return endpoints{}, err
	}
	lock, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return endpoints{}, err
	}
	info, err := lock.Stat()
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 {
		lock.Close()
		return endpoints{}, os.ErrPermission
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return endpoints{}, err
	}
	if err := lock.Chmod(0700); err != nil {
		lock.Close()
		return endpoints{}, err
	}
	if err := lock.Chown(0, gid); err != nil {
		lock.Close()
		return endpoints{}, err
	}
	desktop, err := socket(filepath.Join(dir, "agent.sock"), gid, 0660)
	if err != nil {
		lock.Close()
		return endpoints{}, err
	}
	settings, err := socket(filepath.Join(dir, "settings.sock"), 0, 0600)
	if err != nil {
		desktop.Close()
		lock.Close()
		return endpoints{}, err
	}
	pair := endpoints{desktop: desktop, settings: settings, lock: lock}
	if err := lock.Chmod(0750); err != nil {
		pair.close()
		return endpoints{}, err
	}
	return pair, nil
}

func socket(path string, gid int, mode os.FileMode) (net.Listener, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return nil, os.ErrPermission
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		listener.Close()
		return nil, err
	}
	if err := os.Chown(path, 0, gid); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func dial(ctx context.Context, privileged bool) (net.Conn, error) {
	if privileged {
		return dialUnix(ctx, runtimeDir+"/settings.sock")
	}
	return dialUnix(ctx, runtimeDir+"/agent.sock")
}

func dialUnix(ctx context.Context, path string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if !authorized(conn, true) {
		conn.Close()
		return nil, os.ErrPermission
	}
	return conn, nil
}

func authorized(conn net.Conn, privileged bool) bool {
	if !privileged {
		return true
	}
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := socket.SyscallConn()
	var peer *unix.Ucred
	if err == nil {
		err = raw.Control(func(fd uintptr) {
			peer, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		})
	}
	return err == nil && peer != nil && peer.Uid == 0
}

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
)

const readySocket = "/run/cloudos-win-ready.sock"
const readyPrewarmWait = 1500 * time.Millisecond

func rootPeer(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var root bool
	err = raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		root = err == nil && cred.Uid == 0
	})
	return err == nil && root
}

func useReadyBoot(ctx context.Context, id, verb string) (bool, string, error) {
	if verb == "check" {
		deadline := time.Now().Add(readyPrewarmWait)
		for {
			handled, mode, err := tryUseReadyBoot(ctx, id, verb)
			if handled || err != nil || !prewarmWaitEligible(id) || time.Now().After(deadline) {
				return handled, mode, err
			}
			select {
			case <-ctx.Done():
				return false, "", ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	return tryUseReadyBoot(ctx, id, verb)
}

func tryUseReadyBoot(ctx context.Context, id, verb string) (bool, string, error) {
	if _, err := os.Lstat(readySocket); errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "unix", readySocket)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
			return false, "", nil
		}
		return true, "", err
	}
	defer conn.Close()
	if !rootPeer(conn.(*net.UnixConn)) {
		return true, "", errors.New("无法验证预备进程")
	}
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := fmt.Fprintln(conn, verb, id); err != nil {
		return true, "", err
	}
	line, err := bufio.NewReaderSize(conn, 256).ReadSlice('\n')
	if err != nil {
		return true, "", err
	}
	reply := strings.TrimSuffix(string(line), "\n")
	if reply == "released" {
		return false, "", nil
	}
	if verb == "check" {
		fields := strings.Fields(reply)
		if len(fields) == 4 && fields[0] == "ok" && fields[1] == "check" && fields[2] == id && (fields[3] == "restore" || fields[3] == "persist") {
			return true, fields[3], nil
		}
	} else if reply == "ok "+verb+" "+id {
		return true, verb, nil
	}
	return true, "", errors.New("预备启动未完成，请核对启动回执")
}

func awaitReadyBoot(id, mode string) error {
	if os.Geteuid() != 0 || !recoveryInstanceID.MatchString(id) || (mode != "restore" && mode != "persist") {
		return errors.New("invalid restore preparation")
	}
	defer factorynative.ClearPrewarmState()
	defer os.Remove(warmCommitPath)
	_ = os.Remove(warmCommitPath)
	_ = os.Remove(readySocket)
	baseCtx, cancelTimeout := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancelTimeout()
	ctx, cancel := context.WithCancel(baseCtx)
	defer cancel()
	var committing atomic.Bool
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-signals:
				if !committing.Load() {
					cancel()
					return
				}
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !committing.Load() && factorynative.PrewarmYieldRequested() {
					cancel()
					return
				}
			}
		}
	}()
	started := time.Now()
	marker := p3Marker(winAttempt)
	var selected *net.UnixConn
	var release bool
	var selection time.Time
	wait := func() error {
		_ = os.Remove(readySocket)
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: readySocket, Net: "unix"})
		if err != nil {
			return err
		}
		defer listener.Close()
		closed := make(chan struct{})
		defer close(closed)
		go func() {
			select {
			case <-ctx.Done():
				_ = listener.Close()
			case <-closed:
			}
		}()
		if err := os.Chmod(readySocket, 0600); err != nil {
			return err
		}
		deadline, _ := ctx.Deadline()
		if expiry := time.Now().Add(2 * time.Minute); expiry.Before(deadline) {
			deadline = expiry
		}
		listener.SetDeadline(deadline)
		fmt.Printf("boot-ready id=%s mode=%s prepare=%dms\n", id, mode, time.Since(started).Milliseconds())
		checked := false
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			conn.SetDeadline(time.Now().Add(time.Second))
			if !rootPeer(conn) {
				conn.Close()
				continue
			}
			line, err := bufio.NewReaderSize(conn, 128).ReadSlice('\n')
			if err != nil {
				conn.Close()
				continue
			}
			fields := strings.Fields(strings.TrimSuffix(string(line), "\n"))
			if len(fields) == 2 && fields[0] == "check" {
				if fields[1] != id {
					_, _ = fmt.Fprintln(conn, "released")
					conn.Close()
					continue
				}
				_, err = fmt.Fprintf(conn, "ok check %s %s\n", id, mode)
				conn.Close()
				checked = err == nil
				continue
			}
			selected = conn
			selection = time.Now()
			selected.SetDeadline(selection.Add(25 * time.Second))
			if len(fields) != 2 || fields[0] != mode || fields[1] != id || !checked {
				_, _ = fmt.Fprintln(selected, "released")
				selected.Close()
				selected = nil
				release = true
				return context.Canceled
			}
			if err := writeWarmCommit(id); err != nil {
				_, _ = fmt.Fprintln(selected, "failed")
				selected.Close()
				selected = nil
				return err
			}
			committing.Store(true)
			return marker.available()
		}
	}
	err := factorynative.AwaitWindowsBoot(ctx, id, mode, marker.available, marker.claim, wait)
	if selected != nil {
		defer selected.Close()
		if release || errors.Is(err, context.Canceled) {
			_, _ = fmt.Fprintln(selected, "released")
			release = true
		} else if err == nil {
			fmt.Printf("boot-armed id=%s mode=%s submit=%dms\n", id, mode, time.Since(selection).Milliseconds())
			_, err = fmt.Fprintf(selected, "ok %s %s\n", mode, id)
		} else {
			_, _ = fmt.Fprintln(selected, "failed")
		}
	}
	if release && (err == nil || errors.Is(err, context.Canceled)) {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/lancontrol"
)

const lanDir = "/run/cloudos-lan"
const lanSock = lanDir + "/control.sock"

type lanReply struct {
	State lancontrol.Snapshot `json:"state"`
	Error string              `json:"error,omitempty"`
}

func checkLANDir() error {
	if os.Geteuid() != 0 || os.Getuid() != 0 {
		return errors.New("需要 CloudOS 本机管理权限")
	}
	if err := os.Mkdir(lanDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(lanDir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Sys().(*syscall.Stat_t).Uid != 0 || st.Mode().Perm() != 0700 {
		return errors.New("同传运行目录身份不可信")
	}
	return nil
}

func runLAN(req lancontrol.Request) (lancontrol.Snapshot, error) {
	var empty lancontrol.Snapshot
	if err := checkLANDir(); err != nil {
		return empty, err
	}
	dial := func() (net.Conn, error) { return net.DialTimeout("unix", lanSock, 500*time.Millisecond) }
	conn, err := dial()
	if err != nil && !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT) {
		return empty, err
	}
	if err != nil && req.Verb != "enter" {
		if req.Verb == "status" || req.Verb == "interfaces" || req.Verb == "leave" {
			return lancontrol.Off()
		}
		return empty, errors.New("请先进入同传模式")
	}
	if err != nil {
		cmd := exec.Command("/proc/self/exe", "internal-lan-worker")
		cmd.Dir = "/"
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err = cmd.Start(); err != nil {
			return empty, err
		}
		_ = cmd.Process.Release()
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			conn, err = dial()
			if err == nil {
				break
			}
			time.Sleep(35 * time.Millisecond)
		}
		if err != nil {
			return empty, fmt.Errorf("同传后台未就绪: %w", err)
		}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(14 * time.Second))
	body, err := json.Marshal(req)
	if err != nil {
		return empty, err
	}
	if err = json.NewEncoder(conn).Encode(struct {
		Verb string
		Body json.RawMessage
	}{req.Verb, body}); err != nil {
		return empty, err
	}
	var reply lanReply
	if err = json.NewDecoder(io.LimitReader(conn, 2<<20)).Decode(&reply); err != nil {
		return empty, err
	}
	if reply.Error != "" {
		return empty, errors.New(reply.Error)
	}
	return reply.State, nil
}

func lanWorker() error {
	if err := checkLANDir(); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(lanDir, "worker.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	if st, e := os.Lstat(lanSock); e == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return errors.New("无效的同传控制端点")
		}
		if e = os.Remove(lanSock); e != nil {
			return e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: lanSock, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(lanSock, 0600); err != nil {
		return err
	}
	service := newLANService()
	defer service.Close()
	slots := make(chan struct{}, 12)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(13 * time.Second))
				line, err := bufio.NewReaderSize(conn, lancontrol.MaxCommand+512).ReadSlice('\n')
				var envelope struct {
					Verb string
					Body json.RawMessage
				}
				var reply lanReply
				if err == nil {
					err = json.Unmarshal(line, &envelope)
				}
				if err == nil {
					var req lancontrol.Request
					req, err = lancontrol.Parse(envelope.Verb, bytes.NewReader(envelope.Body))
					if err == nil {
						ctx, cancel := context.WithTimeout(context.Background(), 11*time.Second)
						defer cancel()
						reply.State, err = service.Command(ctx, req)
					}
				}
				if err != nil {
					reply.Error = err.Error()
				}
				_ = json.NewEncoder(conn).Encode(reply)
			}()
		default:
			_ = conn.Close()
		}
	}
}

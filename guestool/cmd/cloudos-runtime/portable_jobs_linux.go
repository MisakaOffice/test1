package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"clouddesktop/guestool/internal/imagegrant"
)

const portableJobRoot = "/run/cloudos-portable-jobs"

func portableDir() error {
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return errors.New("系统映像操作须由已登记的 CloudOS 管理入口执行")
	}
	if err := os.Mkdir(portableJobRoot, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(portableJobRoot)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("unsafe portable job state directory")
	}
	return nil
}

func storePortableJSON(dir, name string, value any) error {
	file, err := os.CreateTemp(dir, ".record-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	encErr := json.NewEncoder(file).Encode(value)
	if err = errors.Join(encErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

func loadPortableJSON(dir, name string, into any) error {
	file, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewDecoder(io.LimitReader(file, 8192)).Decode(into)
}

func openPortableLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func removePortableRecord(dir string) {
	for _, name := range []string{"request", "status", "alive", "cancel"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	_ = os.Remove(dir)
}

func startPortableJob(req portableRequest) (any, error) {
	gate, err := openPortableLock(filepath.Join(portableJobRoot, "active"))
	if err != nil {
		return nil, fmt.Errorf("已有映像传输任务，或无法取得任务锁：%w", err)
	}
	defer gate.Close()
	entries, err := os.ReadDir(portableJobRoot)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && portableJobID.MatchString(entry.Name()) {
			if st, e := entry.Info(); e == nil && time.Since(st.ModTime()) > time.Hour {
				removePortableRecord(filepath.Join(portableJobRoot, entry.Name()))
			}
		}
	}
	if len(entries) > 1024 {
		return nil, errors.New("过多近期映像传输记录")
	}
	if !debugImageActions {
		if err = imagegrant.Consume(req.System, req.Operation); err != nil {
			return nil, err
		}
	}
	var entropy [16]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(entropy[:])
	dir := filepath.Join(portableJobRoot, id)
	if err = os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			removePortableRecord(dir)
		}
	}()
	alive, err := openPortableLock(filepath.Join(dir, "alive"))
	if err != nil {
		return nil, err
	}
	defer alive.Close()
	if err = storePortableJSON(dir, "request", req); err != nil {
		return nil, err
	}
	if err = storePortableJSON(dir, "status", portableStatus{JobID: id, State: "running", Phase: "prepare"}); err != nil {
		return nil, err
	}
	cmd := exec.Command("/proc/self/exe", "internal-portable-worker", id)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "HOME=/"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{gate, alive}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	return map[string]string{"jobId": id}, cmd.Process.Release()
}

func getPortableStatus(req portableRequest) (portableStatus, error) {
	dir := filepath.Join(portableJobRoot, req.Job)
	var saved portableRequest
	var state portableStatus
	if err := loadPortableJSON(dir, "request", &saved); err != nil {
		return state, err
	}
	if saved.System != req.System {
		return state, errors.New("任务不属于所选系统")
	}
	if err := loadPortableJSON(dir, "status", &state); err != nil {
		return state, err
	}
	if state.State != "running" {
		return state, nil
	}
	guard, err := openPortableLock(filepath.Join(dir, "alive"))
	if err == nil {
		defer guard.Close()
		if err = loadPortableJSON(dir, "status", &state); err != nil {
			return state, err
		}
		if state.State == "running" {
			state.State = "failed"
			state.Message = "后台任务已退出，请重新检查映像和移动盘"
			err = storePortableJSON(dir, "status", state)
		}
		return state, err
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return state, err
	}
	if req.Operation == "cancel" {
		f, err := os.OpenFile(filepath.Join(dir, "cancel"), os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return state, err
		}
		if err = f.Close(); err != nil {
			return state, err
		}
		state.Message = "已请求取消；等待当前安全写入阶段结束"
	}
	return state, nil
}

func runPortableCommand(ctx context.Context, req portableRequest) (any, error) {
	profile, err := readFactoryNativeProfile()
	if err != nil {
		return nil, err
	}
	if profile.SystemID != req.System {
		return nil, errors.New("目标系统不是本机登记的 Windows 映像")
	}
	if err = portableDir(); err != nil {
		return nil, err
	}
	switch req.Operation {
	case "export", "import":
		return startPortableJob(req)
	case "status", "cancel":
		return getPortableStatus(req)
	default:
		deadline := 25 * time.Second
		if req.Operation == "preview" {
			deadline = 75 * time.Second
		}
		limited, stop := context.WithTimeout(ctx, deadline)
		defer stop()
		return portableRead(limited, req)
	}
}

func portableWorker(id string) int {
	if !portableJobID.MatchString(id) || portableDir() != nil {
		return 2
	}
	dir := filepath.Join(portableJobRoot, id)
	for idx, path := range []string{filepath.Join(portableJobRoot, "active"), filepath.Join(dir, "alive")} {
		var actual syscall.Stat_t
		st, err := os.Lstat(path)
		if err != nil || syscall.Fstat(3+idx, &actual) != nil || st.Sys().(*syscall.Stat_t).Ino != actual.Ino || st.Sys().(*syscall.Stat_t).Dev != actual.Dev {
			return 2
		}
		syscall.CloseOnExec(3 + idx)
	}
	var req portableRequest
	if err := loadPortableJSON(dir, "request", &req); err != nil {
		return 2
	}
	state := portableStatus{JobID: id, State: "running", Phase: "prepare"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(filepath.Join(dir, "cancel")); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	var updated time.Time
	var mu sync.Mutex
	progress := func(phase string, done, total int64) {
		mu.Lock()
		defer mu.Unlock()
		if phase == state.Phase && time.Since(updated) < 300*time.Millisecond && done != total {
			return
		}
		state.Phase, state.Completed, state.Total = phase, done, total
		updated = time.Now()
		if storePortableJSON(dir, "status", state) != nil {
			cancel()
		}
	}
	err := portableTransfer(ctx, req, progress)
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		state.State = "failed"
		state.Message = err.Error()
		if errors.Is(err, context.Canceled) {
			state.State = "cancelled"
		}
		if len(state.Message) > 1800 {
			state.Message = state.Message[:1800]
		}
	} else {
		state.State = "done"
		state.Phase = "complete"
	}
	if storePortableJSON(dir, "status", state) != nil {
		return 1
	}
	if err != nil {
		return 1
	}
	return 0
}

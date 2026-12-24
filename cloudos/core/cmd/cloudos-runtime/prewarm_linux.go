//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

const (
	warmRequestPath  = "/run/cloudos-win-warm.request"
	warmCommitPath   = "/run/cloudos-prewarm.commit"
	warmDaemonLock   = "/run/cloudos-prewarm-daemon.lock"
	warmMarkerPath   = "/run/cloudos-win-start.submitted"
	warmDaemonRetry  = 350 * time.Millisecond
	warmRespawnDelay = 500 * time.Millisecond
)

func requestWindowsPrewarm(_ context.Context, id string, knownMode ...string) error {
	if os.Geteuid() != 0 || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
		return errors.New("请选择有效的 Windows 实例")
	}
	request := warmRequest{InstanceID: id}
	if len(knownMode) == 1 && (knownMode[0] == "restore" || knownMode[0] == "persist") {
		request.Mode = knownMode[0]
	} else if current := readWarmRequest(); current.InstanceID == id {
		request.Mode = current.Mode
	}
	if err := writeWarmRequest(request); err != nil {
		return err
	}
	return ensurePrewarmDaemon()
}

func writeWarmRequest(request warmRequest) error {
	if request.InstanceID == "" {
		return errors.New("empty prewarm request")
	}
	if !recoveryInstanceID.MatchString(request.InstanceID) || strings.Trim(request.InstanceID, "0") == "" {
		return errors.New("invalid prewarm instance")
	}
	if request.Mode != "" && request.Mode != "restore" && request.Mode != "persist" {
		return errors.New("invalid prewarm mode")
	}
	payload := formatWarmRequest(request)
	if payload == "" {
		return errors.New("empty prewarm request")
	}
	temp := warmRequestPath + "." + strconv.Itoa(os.Getpid())
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(payload)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(temp)
		return errors.Join(writeErr, closeErr)
	}
	if err := os.Rename(temp, warmRequestPath); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

func readWarmRequest() warmRequest {
	data, err := os.ReadFile(warmRequestPath)
	if err != nil {
		return warmRequest{}
	}
	return parseWarmRequest(string(data))
}

func ensurePrewarmDaemon() error {
	lock, err := os.OpenFile(warmDaemonLock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	command := exec.Command(executable, "internal-prewarm")
	command.Env = append(os.Environ(), "CLOUDOS_PREWARM_DAEMON=1")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}

func prewarmDaemonRunning() bool {
	lock, err := os.OpenFile(warmDaemonLock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return false
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return false
}

func prewarmWaitEligible(id string) bool {
	if !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
		return false
	}
	request := readWarmRequest()
	if request.InstanceID != id {
		return false
	}
	if prewarmDaemonRunning() || factorynative.PrewarmActive() {
		return true
	}
	info, err := os.Stat(warmRequestPath)
	return err == nil && time.Since(info.ModTime()) < 2*time.Second
}

func runPrewarmDaemon() error {
	if os.Geteuid() != 0 || os.Getenv("CLOUDOS_PREWARM_DAEMON") != "1" {
		return errors.New("prewarm daemon requires root")
	}
	lock, err := os.OpenFile(warmDaemonLock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	waitPrewarmYield(factorynative.PrewarmYieldPath, 2*time.Second)
	for {
		if _, err := os.Lstat(warmMarkerPath); err == nil {
			return nil
		}
		requested := readWarmRequest()
		if requested.InstanceID == "" {
			time.Sleep(warmDaemonRetry)
			continue
		}
		target, direct := warmTargetFromRequest(requested)
		if !direct {
			var err error
			target, err = selectPrewarmTarget(requested.InstanceID)
			if err != nil {
				time.Sleep(warmDaemonRetry)
				continue
			}
			if requested.Mode != target.Mode {
				_ = writeWarmRequest(warmRequest{InstanceID: target.InstanceID, Mode: target.Mode})
			}
		}
		waitPrewarmYield(factorynative.PrewarmYieldPath, 10*time.Second)
		_ = os.Remove(warmCommitPath)
		_ = os.Remove(readySocket)
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		command := exec.Command(executable, "internal-prepare-boot", target.InstanceID, target.Mode)
		command.Env = append(os.Environ(), "CLOUDOS_PREWARM=1")
		if err := command.Start(); err != nil {
			time.Sleep(warmRespawnDelay)
			continue
		}
		changed := monitorPrewarmChild(command, target)
		if changed {
			continue
		}
		time.Sleep(warmRespawnDelay)
	}
}

func prewarmDefaultInstance() error {
	if os.Geteuid() != 0 {
		return errors.New("default prewarm requires root")
	}
	return runDefaultPrewarm(context.Background(), defaultPrewarmFuncs{
		reconcile: func(ctx context.Context) error {
			_, err := factorynative.ReconcileWindowsInstanceReturn(ctx, "")
			return err
		},
		inventory: factorynative.InstanceInventory,
		warm: func(ctx context.Context, target prewarmTarget) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return startPrewarmTarget(target)
		},
	})
}

// waitPrewarmYield leaves a stable window for the operation that asked prewarm
// to yield, so prewarm does not race it straight back into the lock.
func waitPrewarmYield(path string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return
		}
		if time.Now().After(deadline) {
			_ = os.Remove(path)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func monitorPrewarmChild(command *exec.Cmd, target prewarmTarget) (changed bool) {
	done := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(done)
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	committing := false
	terminating := false
	var commitDeadline time.Time
	var terminateDeadline time.Time
	for {
		select {
		case <-done:
			return changed
		case <-ticker.C:
			if prewarmCommitStarted() {
				if !committing {
					committing = true
					terminating = false
					commitDeadline = time.Now().Add(30 * time.Second)
				}
			}
			if committing {
				if time.Now().After(commitDeadline) {
					_ = command.Process.Kill()
					<-done
					return changed
				}
				continue
			}
			if !terminating {
				if !warmRequestMatchesTarget(readWarmRequest(), target) {
					changed = true
					terminating = true
					terminateDeadline = time.Now().Add(time.Second)
					_ = command.Process.Signal(syscall.SIGTERM)
				}
				continue
			}
			if time.Now().After(terminateDeadline) {
				_ = command.Process.Kill()
				<-done
				return changed
			}
		}
	}
}

func prewarmCommitStarted() bool {
	if _, err := os.Lstat(warmCommitPath); err == nil {
		return true
	}
	_, err := os.Lstat(warmMarkerPath)
	return err == nil
}

func writeWarmCommit(id string) error {
	temp := warmCommitPath + "." + strconv.Itoa(os.Getpid())
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(id + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(temp)
		return errors.Join(writeErr, closeErr)
	}
	if err := os.Rename(temp, warmCommitPath); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

func selectPrewarmTarget(requested string) (prewarmTarget, error) {
	snapshot, err := factorynative.InstanceInventory(context.Background())
	if err != nil {
		return prewarmTarget{}, err
	}
	if snapshot.PendingOperation != nil {
		return prewarmTarget{}, errors.New("pool has a pending operation")
	}
	id := requested
	if id == "" {
		id = snapshot.DefaultInstanceID
	}
	if id == "" {
		for _, row := range snapshot.Systems {
			if prewarmEligible(row) {
				id = row.InstanceID
				break
			}
		}
	}
	for _, row := range snapshot.Systems {
		if row.InstanceID != id || !prewarmEligible(row) {
			continue
		}
		mode := row.WindowsMode()
		if mode != "restore" && mode != "persist" {
			return prewarmTarget{}, errors.New("unsupported Windows mode")
		}
		return prewarmTarget{InstanceID: id, Mode: mode}, nil
	}
	return prewarmTarget{}, errors.New("requested Windows instance is not ready for prewarm")
}

func scheduleInventoryPrewarm(snapshot systemcatalog.Snapshot) {
	target, ok := warmInventoryTarget(snapshot)
	if !ok {
		if readWarmRequest().InstanceID != "" {
			_ = os.Remove(warmRequestPath)
		}
		return
	}
	if err := startPrewarmTarget(target); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

func startPrewarmTarget(target prewarmTarget) error {
	desired := warmRequest{InstanceID: target.InstanceID, Mode: target.Mode}
	if current := readWarmRequest(); current != desired {
		if err := writeWarmRequest(desired); err != nil {
			return err
		}
	}
	return ensurePrewarmDaemon()
}

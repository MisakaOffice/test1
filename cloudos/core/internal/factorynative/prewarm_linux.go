package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	PrewarmActivePath = "/run/cloudos-prewarm.pid"
	PrewarmYieldPath  = "/run/cloudos-prewarm.yield"
)

func prewarmProcess() bool {
	return os.Getenv("CLOUDOS_PREWARM") == "1"
}

func markPrewarmActive() error {
	data := []byte(strconv.Itoa(os.Getpid()) + "\n")
	file, err := os.CreateTemp(filepath.Dir(PrewarmActivePath), ".cloudos-prewarm.pid-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	defer os.Remove(temp)
	if err := file.Chmod(0600); err != nil {
		return errors.Join(err, file.Close())
	}
	count, writeErr := file.Write(data)
	if writeErr == nil && count != len(data) {
		writeErr = fmt.Errorf("short prewarm marker write")
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(temp, PrewarmActivePath); err != nil {
		return err
	}
	return nil
}

func ClearPrewarmState() {
	_ = os.Remove(PrewarmYieldPath)
	_ = os.Remove(PrewarmActivePath)
}

func PrewarmYieldRequested() bool {
	_, err := os.Lstat(PrewarmYieldPath)
	return err == nil
}

func PrewarmActive() bool {
	return prewarmActive()
}

func requestPrewarmYield() error {
	file, err := os.OpenFile(PrewarmYieldPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	data := []byte(strconv.Itoa(os.Getpid()) + "\n")
	count, err := file.Write(data)
	if err == nil && count != len(data) {
		err = fmt.Errorf("short prewarm yield write")
	}
	return errors.Join(err, file.Close())
}

// clearPrewarmYield drops a yield request once the requester has the lock, so
// prewarm can resume instead of pausing for the full yield timeout.
func clearPrewarmYield(path string, pid int) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if strings.TrimSpace(string(raw)) == strconv.Itoa(pid) {
		_ = os.Remove(path)
	}
}

func prewarmActive() bool {
	raw, err := os.ReadFile(PrewarmActivePath)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	parts := bytes.Split(cmdline, []byte{0})
	for _, part := range parts {
		if bytes.Equal(part, []byte("internal-prepare-boot")) || bytes.Equal(part, []byte("internal-prepare-restore")) {
			return true
		}
	}
	return false
}

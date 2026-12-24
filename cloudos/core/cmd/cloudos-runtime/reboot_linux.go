//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const fastRebootDelay = 180 * time.Millisecond

func scheduleFastReboot(context.Context) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	command := exec.Command(executable, "internal-fast-reboot")
	command.Env = append(os.Environ(), "CLOUDOS_FAST_REBOOT=1")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}

func runFastReboot() error {
	if os.Geteuid() != 0 || os.Getenv("CLOUDOS_FAST_REBOOT") != "1" {
		return errors.New("fast reboot requires root")
	}
	time.Sleep(fastRebootDelay)
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART); err != nil {
		if fallback := exec.Command("/usr/bin/systemctl", "reboot", "--force", "--force").Run(); fallback != nil {
			return errors.Join(fmt.Errorf("reboot syscall failed: %w", err), fallback)
		}
		return nil
	}
	return nil
}

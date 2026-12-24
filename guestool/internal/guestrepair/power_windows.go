package guestrepair

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	hiberbootKeyPath   = `SYSTEM\CurrentControlSet\Control\Session Manager\Power`
	hiberbootValueName = "HiberbootEnabled"
	powercfgTimeout    = 30 * time.Second

	shutdownReasonPlanned = 0x80020004
	shutdownMessage       = "CloudOS 自动修复完成，正在重启"
	shutdownTimeout       = 5
)

var (
	regSetValueEx          = advapi32.NewProc("RegSetValueExW")
	initiateSystemShutdown = advapi32.NewProc("InitiateSystemShutdownExW")
)

func disableHiberboot() error {
	subkey, err := syscall.UTF16PtrFromString(hiberbootKeyPath)
	if err != nil {
		return err
	}
	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, subkey, 0, syscall.KEY_SET_VALUE|syscall.KEY_WOW64_64KEY, &key); err != nil {
		return winError("RegOpenKeyExW "+hiberbootKeyPath, err)
	}
	defer syscall.RegCloseKey(key)
	valueName, err := syscall.UTF16PtrFromString(hiberbootValueName)
	if err != nil {
		return err
	}
	var value uint32
	status, _, _ := regSetValueEx.Call(uintptr(key), uintptr(unsafe.Pointer(valueName)), 0, syscall.REG_DWORD, uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value))
	if status != 0 {
		return winError("RegSetValueExW "+hiberbootValueName, syscall.Errno(status))
	}
	return nil
}

func disableHibernation() error {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	ctx, cancel := context.WithTimeout(context.Background(), powercfgTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(systemRoot, "System32", "powercfg.exe"), "/h", "off")
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := command.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail != "" {
			return fmt.Errorf("powercfg /h off: %w: %s", err, detail)
		}
		return fmt.Errorf("powercfg /h off: %w", err)
	}
	return nil
}

func hardenPowerSettings() error {
	return errors.Join(disableHiberboot(), disableHibernation())
}

func rebootForRepair() error {
	message, err := syscall.UTF16PtrFromString(shutdownMessage)
	if err != nil {
		return err
	}
	ok, _, callErr := initiateSystemShutdown.Call(0, uintptr(unsafe.Pointer(message)), shutdownTimeout, 1, 1, shutdownReasonPlanned)
	if ok == 0 {
		return winError("InitiateSystemShutdownExW", callErr)
	}
	return nil
}

package winprovision

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")

func windowsDirectory() (string, error) {
	var buffer [32768]uint16
	count, _, err := kernel.NewProc("GetWindowsDirectoryW").Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if count == 0 || count >= uintptr(len(buffer)) {
		return "", fmt.Errorf("resolve active Windows directory: %w", err)
	}
	return syscall.UTF16ToString(buffer[:count]), nil
}

func guardPE(ctx context.Context, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key, _ := syscall.UTF16PtrFromString(`SYSTEM\CurrentControlSet\Control\MiniNT`)
	var handle syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, key, 0, syscall.KEY_READ, &handle); err != nil {
		return errors.New("run this tool in Windows PE, not the installed operating system")
	}
	syscall.RegCloseKey(handle)
	if len(root) != 3 || ((root[0] < 'A' || root[0] > 'Z') && (root[0] < 'a' || root[0] > 'z')) || root[1:] != `:\` {
		return errors.New("target must be a mounted local Windows volume root, e.g. W:\\")
	}
	live, err := windowsDirectory()
	if err != nil {
		return err
	}
	if strings.EqualFold(filepath.VolumeName(live), filepath.VolumeName(root)) {
		return errors.New("refusing the live Windows volume")
	}
	path, _ := syscall.UTF16PtrFromString(root)
	drive, _, _ := kernel.NewProc("GetDriveTypeW").Call(uintptr(unsafe.Pointer(path)))
	if drive != 3 {
		return errors.New("target must be a fixed local volume")
	}
	name, err := os.Stat(filepath.Join(root, "Windows"))
	if err != nil {
		return err
	}
	current, err := os.Stat(live)
	if err != nil {
		return err
	}
	if os.SameFile(name, current) {
		return errors.New("target aliases the Windows PE environment")
	}
	return nil
}

func systemTool(ctx context.Context, name string, args ...string) (string, error) {
	if name != "dism.exe" && name != "reg.exe" {
		return "", errors.New("unexpected system tool")
	}
	windows, err := windowsDirectory()
	if err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, filepath.Join(windows, "System32", name), args...)
	command.Dir = filepath.Join(windows, "System32")
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s failed: %w: %s", name, err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

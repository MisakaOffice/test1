package vhdxprep

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const controlKey = `SYSTEM\CurrentControlSet\Control`

func systemDirectory() (string, error) {
	if runtime.GOARCH != "amd64" {
		return "", errors.New("only x64 WinPE is supported")
	}
	var miniNT syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, utf16Ptr(controlKey+`\MiniNT`), 0, syscall.KEY_READ, &miniNT); err != nil {
		return "", errors.New("refusing to run outside Windows PE (MiniNT key missing or unreadable)")
	}
	syscall.RegCloseKey(miniNT)
	var firmware uint32
	ok, _, err := kernel.NewProc("GetFirmwareType").Call(uintptr(unsafe.Pointer(&firmware)))
	if ok == 0 || firmware != 2 {
		return "", fmt.Errorf("requires UEFI-booted Windows PE: %v", err)
	}
	var buffer [260]uint16
	length, _, err := kernel.NewProc("GetSystemDirectoryW").Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if length == 0 || length >= uintptr(len(buffer)) {
		return "", fmt.Errorf("resolve trusted System32: %w", err)
	}
	system := syscall.UTF16ToString(buffer[:length])
	if len(system) < 4 || !drivePattern.MatchString(system[:2]) || !strings.EqualFold(system[2:], `\Windows\System32`) {
		return "", errors.New("requires the standard RAM-booted Windows PE System32 location")
	}
	return system, nil
}

func peString(key syscall.Handle, name string) (string, error) {
	var buffer [256]uint16
	var kind uint32
	length := uint32(2 * len(buffer))
	err := syscall.RegQueryValueEx(key, utf16Ptr(name), nil, &kind, (*byte)(unsafe.Pointer(&buffer[0])), &length)
	if err != nil || kind != syscall.REG_SZ || length > uint32(len(buffer)*2) || length < 2 || length%2 != 0 || buffer[length/2-1] != 0 {
		return "", fmt.Errorf("read WinPE %s (run trusted wpeutil UpdateBootInfo first): %v", name, err)
	}
	return syscall.UTF16ToString(buffer[:length/2]), nil
}

func peMedia() (mountedVolume, error) {
	var control syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, utf16Ptr(controlKey), 0, syscall.KEY_READ, &control); err != nil {
		return mountedVolume{}, err
	}
	defer syscall.RegCloseKey(control)
	bootType, err := peString(control, "PEBootType")
	if err != nil {
		return mountedVolume{}, err
	}
	if !strings.EqualFold(bootType, "Ramdisk:SourceIdentified") {
		return mountedVolume{}, errors.New("requires RAM-booted WinPE with an identified, separately mounted GPT boot medium")
	}
	source, err := peString(control, "PEBootRamdiskSourceDrive")
	if err != nil {
		return mountedVolume{}, err
	}
	source = strings.ToUpper(strings.TrimSuffix(source, `\`))
	if !drivePattern.MatchString(source) {
		return mountedVolume{}, errors.New("WinPE source does not identify a direct local volume")
	}
	volume, err := mounted(source, true)
	if err != nil {
		return mountedVolume{}, fmt.Errorf("verify WinPE source disk: %w", err)
	}
	return volume, nil
}

type tokenPrivilege struct {
	count      uint32
	luid       [2]uint32
	attributes uint32
}

func currentFirmwarePartition() (partition, error) {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return partition{}, err
	}
	var token syscall.Token
	if err := syscall.OpenProcessToken(process, syscall.TOKEN_QUERY|syscall.TOKEN_ADJUST_PRIVILEGES, &token); err != nil {
		return partition{}, fmt.Errorf("open WinPE token: %w", err)
	}
	defer token.Close()
	privilege := tokenPrivilege{count: 1, attributes: 2}
	ret, _, err := advapi.NewProc("LookupPrivilegeValueW").Call(0, uintptr(unsafe.Pointer(utf16Ptr("SeSystemEnvironmentPrivilege"))), uintptr(unsafe.Pointer(&privilege.luid)))
	if ret == 0 {
		return partition{}, fmt.Errorf("find read firmware privilege: %w", err)
	}
	var previous tokenPrivilege
	var previousSize uint32
	adjust := advapi.NewProc("AdjustTokenPrivileges")
	ret, _, err = adjust.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&privilege)), unsafe.Sizeof(previous), uintptr(unsafe.Pointer(&previous)), uintptr(unsafe.Pointer(&previousSize)))
	if ret == 0 || !errors.Is(err, syscall.Errno(0)) {
		return partition{}, fmt.Errorf("cannot read UEFI boot origin; run from elevated WinPE: %w", err)
	}
	defer adjust.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&previous)), 0, 0, 0)

	readVariable := func(name string, limit int) ([]byte, error) {
		const efiGlobal = "{8be4df61-93ca-11d2-aa0d-00e098032b8c}"
		data := make([]byte, limit)
		size, _, err := kernel.NewProc("GetFirmwareEnvironmentVariableW").Call(uintptr(unsafe.Pointer(utf16Ptr(name))), uintptr(unsafe.Pointer(utf16Ptr(efiGlobal))), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
		if size == 0 || size > uintptr(len(data)) {
			return nil, fmt.Errorf("read UEFI %s: %w", name, err)
		}
		return data[:size], nil
	}
	data, err := readVariable("BootCurrent", 2)
	if err != nil || len(data) != 2 {
		return partition{}, fmt.Errorf("cannot identify the live WinPE ESP: %v", err)
	}
	option, err := readVariable(fmt.Sprintf("Boot%04X", le.Uint16(data)), 65536)
	if err != nil {
		return partition{}, err
	}
	return parseBootOption(option)
}

package guestrepair

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

const (
	errorEnvVarNotFound = syscall.Errno(203)
	firmwareBufferSize  = 4096
)

var (
	getFirmwareVariable = kernel32.NewProc("GetFirmwareEnvironmentVariableW")
	setFirmwareVariable = kernel32.NewProc("SetFirmwareEnvironmentVariableW")
)

var errIntentAbsent = errors.New("CloudOSBootIntent firmware variable is absent")

func intentNames() (*uint16, *uint16) {
	name, _ := syscall.UTF16PtrFromString(IntentVariableName)
	guid, _ := syscall.UTF16PtrFromString(IntentVendorGUID)
	return name, guid
}

func readIntentVariable() ([]byte, error) {
	name, guid := intentNames()
	buffer := make([]byte, firmwareBufferSize)
	size, _, err := getFirmwareVariable.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(guid)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if size == 0 {
		if errors.Is(err, errorEnvVarNotFound) {
			return nil, errIntentAbsent
		}
		return nil, winError("GetFirmwareEnvironmentVariableW", err)
	}
	if size > uintptr(len(buffer)) {
		return nil, fmt.Errorf("GetFirmwareEnvironmentVariableW returned %d bytes for a %d byte buffer", size, len(buffer))
	}
	return buffer[:size], nil
}

func deleteIntentVariable() error {
	name, guid := intentNames()
	ok, _, err := setFirmwareVariable.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(guid)), 0, 0)
	if ok == 0 {
		return winError("SetFirmwareEnvironmentVariableW delete", err)
	}
	_, err = readIntentVariable()
	if errors.Is(err, errIntentAbsent) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("confirm CloudOSBootIntent deletion: %w", err)
	}
	return errors.New("CloudOSBootIntent still present after deletion")
}

func ProbeIntent() (string, bool, error) {
	if err := enablePrivileges("SeSystemEnvironmentPrivilege"); err != nil {
		return "", false, err
	}
	data, err := readIntentVariable()
	if errors.Is(err, errIntentAbsent) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	systemID, ok := ParseIntent(data)
	if !ok {
		return "", false, fmt.Errorf("CloudOSBootIntent has unrecognized content (%d bytes)", len(data))
	}
	return systemID, true, nil
}

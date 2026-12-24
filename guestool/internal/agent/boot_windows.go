package agent

import (
	"errors"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func bootID() (string, error) {
	var info struct {
		Identifier windows.GUID
		Firmware   uint32
		Padding    uint32
		Flags      uint64
	}
	var size uint32
	if err := windows.NtQuerySystemInformation(windows.SystemBootEnvironmentInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), &size); err != nil {
		return "", err
	}
	value := strings.ToLower(strings.Trim(info.Identifier.String(), "{}"))
	if size < 16 || info.Identifier == (windows.GUID{}) || len(value) != 36 {
		return "", errors.New("invalid Windows boot identifier")
	}
	return value, nil
}

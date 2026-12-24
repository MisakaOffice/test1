package guestrepair

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	lookupPrivilege  = advapi32.NewProc("LookupPrivilegeValueW")
	adjustPrivileges = advapi32.NewProc("AdjustTokenPrivileges")
)

func enablePrivileges(privileges ...string) (err error) {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return err
	}
	var token syscall.Token
	if err := syscall.OpenProcessToken(process, syscall.TOKEN_QUERY|syscall.TOKEN_ADJUST_PRIVILEGES, &token); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, token.Close()) }()
	for _, privilege := range privileges {
		name, _ := syscall.UTF16PtrFromString(privilege)
		value := [4]uint32{1, 0, 0, 2}
		ok, _, callErr := lookupPrivilege.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&value[1])))
		if ok == 0 {
			return winError("LookupPrivilegeValueW "+privilege, callErr)
		}
		ok, _, callErr = adjustPrivileges.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&value[0])), 0, 0, 0)
		if ok == 0 || !errors.Is(callErr, syscall.Errno(0)) {
			return winError("enable "+privilege, callErr)
		}
	}
	return nil
}

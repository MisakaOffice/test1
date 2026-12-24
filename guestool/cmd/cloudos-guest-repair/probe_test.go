//go:build windows

package main

import (
	"errors"
	"syscall"
	"testing"
	"unsafe"

	"clouddesktop/guestool/internal/guestrepair"
)

func TestProbeIntent(t *testing.T) {
	if !elevated(t) {
		t.Skip("ProbeIntent needs an elevated token with SeSystemEnvironmentPrivilege")
	}
	systemID, present, err := guestrepair.ProbeIntent()
	if errors.Is(err, syscall.Errno(1)) {
		t.Skipf("firmware variables unavailable (legacy BIOS boot): %v", err)
	}
	if err != nil {
		t.Fatalf("ProbeIntent: %v", err)
	}
	if present {
		t.Logf("CloudOSBootIntent present: repair for system %q", systemID)
		return
	}
	t.Log("CloudOSBootIntent absent (expected on a developer host)")
}

func elevated(t *testing.T) bool {
	t.Helper()
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		t.Fatalf("GetCurrentProcess: %v", err)
	}
	var token syscall.Token
	if err := syscall.OpenProcessToken(process, syscall.TOKEN_QUERY, &token); err != nil {
		t.Fatalf("OpenProcessToken: %v", err)
	}
	defer token.Close()
	var elevation uint32
	var returned uint32
	const tokenElevation = 20
	err = syscall.GetTokenInformation(token, tokenElevation, (*byte)(unsafe.Pointer(&elevation)), uint32(unsafe.Sizeof(elevation)), &returned)
	if err != nil {
		t.Fatalf("GetTokenInformation: %v", err)
	}
	return elevation != 0
}

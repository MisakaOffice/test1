package vhdxprep

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestWinPEGuardRefusesOrdinaryWindows(t *testing.T) {
	var key syscall.Handle
	err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, utf16Ptr(controlKey+`\MiniNT`), 0, syscall.KEY_READ, &key)
	if err == nil {
		syscall.RegCloseKey(key)
		t.Skip("not running the installed-Windows refusal test inside WinPE")
	}
	if !errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		t.Skipf("could not check MiniNT key: %v", err)
	}
	_, err = Run(context.Background(), exampleConfig())
	if err == nil || !strings.Contains(err.Error(), "refusing to run outside Windows PE") {
		t.Fatalf("ordinary Windows not rejected by WinPE guard: %v", err)
	}
}

func TestDiskExportReadBufferIsSectorAligned(t *testing.T) {
	buffer := diskReadBuffer()
	if len(buffer) != 1<<20 || uintptr(unsafe.Pointer(&buffer[0]))%4096 != 0 {
		t.Fatalf("disk read buffer is not sector aligned")
	}
}

func TestWindowsVolumeSyntax(t *testing.T) {
	root := `\\?\Volume{` + testCache + `}\`
	if !volumeGUIDPattern.MatchString(root) || root[11:47] != testCache {
		t.Fatalf("valid GUID root not recognized: %s", root)
	}
	for _, bad := range []string{`\??\P:\Temp`, `\Device\HarddiskVolumeShadowCopy4`, `\Device\Mup`} {
		if ntVolumePattern.MatchString(bad) {
			t.Fatalf("matched alias or snapshot volume: %s", bad)
		}
	}
	name := volumeName{drive: "P:", device: `\Device\HarddiskVolume4`, guidRoot: root}
	base := exampleConfig().basePath()
	if !name.matchesParent(root+base[1:], base) || name.matchesParent(`R:`+base, base) {
		t.Fatal("provider parent path was not bound to the same verified volume")
	}
	if name.matchesParent(root+`CloudOS\Bases\`+testBaseKey+`\base.vhdx`, base) {
		t.Fatal("accepted the old cross-directory provider path")
	}
}

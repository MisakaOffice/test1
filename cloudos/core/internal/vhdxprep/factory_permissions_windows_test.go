package vhdxprep

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestFactoryDACLWindowsReadbackDoesNotPropagate(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("requires Windows amd64")
	}
	directory := t.TempDir()
	var fs [32]uint16
	drive := filepath.VolumeName(directory) + `\`
	ret, _, _ := kernel.NewProc("GetVolumeInformationW").Call(uintptr(unsafe.Pointer(utf16Ptr(drive))), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&fs[0])), uintptr(len(fs)))
	if ret == 0 || syscall.UTF16ToString(fs[:]) != "NTFS" {
		t.Skip("temporary directory is not on NTFS")
	}
	parent, err := openHandle(directory, maximumAllowed, syscall.FILE_SHARE_READ, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(parent)
	original, _, err := readFactoryAccess(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := setFactoryDACL(parent, original); err != nil {
			t.Errorf("restore temporary directory ACL: %v", err)
		}
	}()
	child := filepath.Join(directory, "unrelated.txt")
	if err := os.WriteFile(child, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	readChild := func() accessState {
		handle, err := openHandle(child, readControl, syscall.FILE_SHARE_READ, syscall.OPEN_EXISTING, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.CloseHandle(handle)
		state, _, err := readFactoryAccess(handle)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := readChild()
	desired := protectedFactoryAccess(original.Owner)
	if err := setFactoryDACL(parent, desired); err != nil {
		t.Fatal(err)
	}
	if actual, _, err := readFactoryAccess(parent); err != nil || !actual.matches(desired) {
		t.Fatalf("protected ACL readback: %+v (%v)", actual, err)
	}
	if !readChild().matches(before) {
		t.Fatal("directory ACL update propagated to a child")
	}
	if err := setFactoryDACL(parent, original); err != nil {
		t.Fatal(err)
	}
	if actual, _, err := readFactoryAccess(parent); err != nil || !actual.matches(original) {
		t.Fatalf("original ACL readback: %+v (%v)", actual, err)
	}
	if !readChild().matches(before) {
		t.Fatal("directory ACL rollback propagated to a child")
	}
}

func TestFactoryACLBackupDoesNotOverwriteExistingRecord(t *testing.T) {
	destination := filepath.Join(t.TempDir(), "backup.json")
	if err := os.WriteFile(destination, []byte("preserve me"), 0600); err != nil {
		t.Fatal(err)
	}
	volume, err := getDriveName(filepath.VolumeName(destination), false)
	if err != nil {
		t.Skipf("temporary directory is not on a direct fixed volume: %v", err)
	}
	_, err = writeFactoryACLBackup(volumePath(volume, destination[len(filepath.VolumeName(destination)):]), factoryACLBackup{Version: 1})
	if !errors.Is(err, syscall.ERROR_ALREADY_EXISTS) && !errors.Is(err, syscall.ERROR_FILE_EXISTS) {
		t.Fatalf("did not refuse existing backup: %v", err)
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "preserve me" {
		t.Fatalf("original backup changed: %q (%v)", data, err)
	}
}

func TestFactoryDACLBackupPinsExactVolumePath(t *testing.T) {
	directory := t.TempDir()
	parent, err := openHandle(directory, fileReadAttrs, fileShare, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(parent)
	canonical, err := finalPath(parent)
	if err != nil {
		t.Skipf("temporary directory is not on a GUID volume: %v", err)
	}
	end := strings.Index(canonical, `}\`)
	if end < 0 {
		t.Fatalf("no canonical volume root in %q", canonical)
	}
	root, err := checkPath(canonical[:end+2], true, false, fileReadAttrs, syscall.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	defer root.close()
	path := canonical + `\backup.json`
	pin, err := writeFactoryACLBackup(path, factoryACLBackup{Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	if err := os.Remove(path); !errors.Is(err, syscall.Errno(32)) {
		t.Fatalf("verified backup was not pinned against deletion: %v", err)
	}
}

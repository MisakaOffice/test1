package agent

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func machineUUID() (string, error) {
	getTable := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemFirmwareTable")
	const rawSMBIOS = 0x52534d42
	size, _, _ := getTable.Call(rawSMBIOS, 0, 0, 0)
	if size < 8 || size > 1<<20 {
		return "", errState
	}
	data := make([]byte, size)
	count, _, _ := getTable.Call(rawSMBIOS, 0, uintptr(unsafe.Pointer(&data[0])), size)
	if count != size || int(binary.LittleEndian.Uint32(data[4:])) != len(data)-8 {
		return "", errState
	}
	for table := data[8:]; len(table) >= 4 && table[0] != 127; {
		length := int(table[1])
		if length < 4 || length > len(table) {
			break
		}
		if table[0] == 1 && length >= 24 {
			return hex.EncodeToString(table[8:24]), nil
		}
		end := bytes.Index(table[length:], []byte{0, 0})
		if end < 0 {
			break
		}
		table = table[length+end+2:]
	}
	return "", errState
}

func localPath(path string) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || strings.Contains(path[2:], ":") {
		return false
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_FIXED
}

func linked(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func adminSID(sid *windows.SID) bool {
	return sid != nil && sid.IsValid() && (sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid))
}

func protected(file *os.File, directory bool) bool {
	handle := windows.Handle(file.Fd())
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(handle, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory || !directory && info.NumberOfLinks != 1 {
		return false
	}
	security, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := security.Owner()
	if err != nil || !adminSID(owner) {
		return false
	}
	acl, _, err := security.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return false
	}
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, index, &ace) != nil || ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceSize < 16 || !adminSID((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			return false
		}
	}
	return true
}

func syncState(*os.Root) error { return nil }

func lockState(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{Offset: 32})
}

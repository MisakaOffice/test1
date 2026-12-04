package datamount

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"clouddesktop/guestool/internal/vhdhandoff"
)

const (
	readControl          = 0x00020000
	deleteAccess         = 0x00010000
	fileReadAttributes   = 0x80
	fileListDirectory    = 0x01
	fileDispositionInfo  = 4
	diskFileType         = 1
	unsupportedFileAttrs = 0x00004000 | 0x00001000 | 0x00000800 | syscall.FILE_ATTRIBUTE_REPARSE_POINT
)

var (
	finalPathProc         = kernel32.NewProc("GetFinalPathNameByHandleW")
	setFileInfoProc       = kernel32.NewProc("SetFileInformationByHandle")
	getSecurityInfoProc   = advapi32.NewProc("GetSecurityInfo")
	getACLInformationProc = advapi32.NewProc("GetAclInformation")
	getACEProc            = advapi32.NewProc("GetAce")
	isValidSIDProc        = advapi32.NewProc("IsValidSid")
)

func protectedACL(handle syscall.Handle, ownerSID string) error {
	const (
		fileObject         = 1
		ownerAndDACL       = 5
		aclSizeInformation = 2
		inheritOnlyACE     = 0x08
	)
	unsafeACL := errors.New("NTFS ACL does not restrict access to the registered identities")
	var owner *syscall.SID
	var acl, descriptor syscall.Handle
	status, _, _ := getSecurityInfoProc.Call(uintptr(handle), fileObject, ownerAndDACL, uintptr(unsafe.Pointer(&owner)), 0,
		uintptr(unsafe.Pointer(&acl)), 0, uintptr(unsafe.Pointer(&descriptor)))
	if err := statusError("GetSecurityInfo", status); err != nil {
		return err
	}
	defer syscall.LocalFree(descriptor)
	if owner == nil || acl == 0 {
		return unsafeACL
	}
	ownerText, err := owner.String()
	if err != nil {
		return unsafeACL
	}
	var sizes [3]uint32
	ok, _, callErr := getACLInformationProc.Call(uintptr(acl), uintptr(unsafe.Pointer(&sizes[0])), unsafe.Sizeof(sizes), aclSizeInformation)
	if ok == 0 {
		return winError("GetAclInformation", callErr)
	}
	if sizes[0] == 0 || sizes[0] > 1024 {
		return unsafeACL
	}
	grants := make([]accessGrant, 0, sizes[0])
	for index := uint32(0); index < sizes[0]; index++ {
		var ace *struct {
			kind, flags byte
			size        uint16
			mask, sid   uint32
		}
		ok, _, callErr := getACEProc.Call(uintptr(acl), uintptr(index), uintptr(unsafe.Pointer(&ace)))
		if ok == 0 {
			return winError("GetAce", callErr)
		}
		if ace == nil || ace.size < 16 || ace.kind != 0 {
			return unsafeACL
		}
		sid := (*syscall.SID)(unsafe.Pointer(&ace.sid))
		valid, _, _ := isValidSIDProc.Call(uintptr(unsafe.Pointer(sid)))
		if valid == 0 {
			return unsafeACL
		}
		text, err := sid.String()
		if err != nil {
			return unsafeACL
		}
		grants = append(grants, accessGrant{sid: text, mask: ace.mask, inheritOnly: ace.flags&inheritOnlyACE != 0})
	}
	if !restrictsAccess(ownerText, ownerSID, grants) {
		return unsafeACL
	}
	return nil
}

func checkedObject(path string, directory bool, access, share uint32, expectedPath string) (syscall.Handle, error) {
	handle, err := openPath(path, access|readControl|fileReadAttributes, share,
		syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	if err := verifyObject(handle, directory, expectedPath); err != nil {
		syscall.CloseHandle(handle)
		return syscall.InvalidHandle, err
	}
	return handle, nil
}

func verifyObject(handle syscall.Handle, directory bool, expectedPath string) error {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&unsupportedFileAttrs != 0 || (info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0) != directory || (!directory && info.NumberOfLinks != 1) {
		return errors.New("unexpected link, object type, compression, encryption or offline file")
	}
	if !directory {
		kind, err := syscall.GetFileType(handle)
		if err != nil || kind != diskFileType {
			return errors.New("not a regular disk file")
		}
	}
	if expectedPath != "" {
		var buffer [1024]uint16
		size, _, err := finalPathProc.Call(uintptr(handle), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 1)
		if size == 0 || size >= uintptr(len(buffer)) {
			return winError("GetFinalPathNameByHandleW", err)
		}
		if !strings.EqualFold(strings.TrimRight(syscall.UTF16ToString(buffer[:size]), `\`), strings.TrimRight(expectedPath, `\`)) {
			return errors.New("opened object resolves outside its exact bound volume path")
		}
	}
	return nil
}

type pinnedPaths []syscall.Handle

func (paths *pinnedPaths) directory(path, expectedPath string) error {
	handle, err := checkedObject(path, true, fileListDirectory, syscall.FILE_SHARE_READ, expectedPath)
	if err != nil {
		return err
	}
	if err := protectedACL(handle, ""); err != nil {
		syscall.CloseHandle(handle)
		return err
	}
	*paths = append(*paths, handle)
	return nil
}

func (paths pinnedPaths) close() error {
	var err error
	for index := len(paths) - 1; index >= 0; index-- {
		err = errors.Join(err, syscall.CloseHandle(paths[index]))
	}
	return err
}

func readSmall(file *os.File) ([]byte, error) {
	contents, err := io.ReadAll(io.LimitReader(file, vhdhandoff.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(contents) > vhdhandoff.MaxBytes {
		return nil, errors.New("protected record is too large")
	}
	return contents, nil
}

func loadConfiguration() (config configuration, present bool, err error) {
	system, err := systemDirectory()
	if err != nil {
		return config, false, err
	}
	directory := system + `\CloudOS`
	var paths pinnedPaths
	if err := paths.directory(directory, ""); err != nil {
		if absent(err) {
			return config, false, nil
		}
		return config, false, fmt.Errorf("verify System32 CloudOS directory: %w", err)
	}
	defer func() { err = errors.Join(err, paths.close()) }()
	path := directory + `\datamount.json`
	handle, err := checkedObject(path, false, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, "")
	if absent(err) {
		return config, false, nil
	}
	if err != nil {
		return config, false, fmt.Errorf("open datamount configuration: %w", err)
	}
	file := os.NewFile(uintptr(handle), "datamount configuration")
	defer func() { err = errors.Join(err, file.Close()) }()
	if err := protectedACL(handle, ""); err != nil {
		return config, false, fmt.Errorf("verify datamount configuration ACL: %w", err)
	}
	contents, err := readSmall(file)
	if err != nil {
		return config, false, err
	}
	config, err = parseConfig(contents)
	clear(contents)
	return config, true, err
}

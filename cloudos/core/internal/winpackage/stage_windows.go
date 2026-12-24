package winpackage

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

func newSignatureStage() (string, error) {
	base, err := filepath.Abs(os.TempDir())
	if err != nil || !unlinkedWindowsPath(base) || !volumeSupportsACLs(base) {
		return "", errors.New("signature verification requires an unlinked local temporary directory on a volume with persistent ACLs")
	}
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	sid, err := user.User.Sid.String()
	if err != nil {
		return "", err
	}
	return createSignatureStage(base, sid)
}

func volumeSupportsACLs(path string) bool {
	if !localWindowsPath(path) {
		return false
	}
	volume, _ := syscall.UTF16PtrFromString(filepath.VolumeName(path) + `\`)
	getInfo := kernel32.NewProc("GetVolumeInformationW")
	if getInfo.Find() != nil {
		return false
	}
	var flags uint32
	const persistentACLs = 0x8
	ok, _, _ := getInfo.Call(uintptr(unsafe.Pointer(volume)), 0, 0, 0, 0, uintptr(unsafe.Pointer(&flags)), 0, 0)
	return ok != 0 && flags&persistentACLs != 0
}

func createSignatureStage(base, sid string) (string, error) {
	path := filepath.Join(base, "CloudOSLayerDisk-verify-"+rand.Text())
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	dacl, err := syscall.UTF16PtrFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return "", err
	}
	convert := syscall.NewLazyDLL("advapi32.dll").NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	if err := convert.Find(); err != nil {
		return "", err
	}
	var securityDescriptor uintptr
	if ok, _, err := convert.Call(uintptr(unsafe.Pointer(dacl)), 1, uintptr(unsafe.Pointer(&securityDescriptor)), 0); ok == 0 {
		return "", err
	}
	defer syscall.LocalFree(syscall.Handle(securityDescriptor))
	attrs := syscall.SecurityAttributes{Length: uint32(unsafe.Sizeof(syscall.SecurityAttributes{})), SecurityDescriptor: securityDescriptor}
	if err := syscall.CreateDirectory(name, &attrs); err != nil {
		return "", err
	}
	return path, nil
}

func stagePackageFile(path string, data []byte) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return nil, err
	}
	file, err = lockedRegularFile(path)
	if err != nil {
		return nil, err
	}
	if err := matchesStage(file, data); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func matchesStage(file *os.File, expected []byte) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != int64(len(expected)) {
		return fmt.Errorf("%w: staged file changed", errInvalidPackage)
	}
	var buffer [64 << 10]byte
	for offset := 0; offset < len(expected); {
		end := min(offset+len(buffer), len(expected))
		chunk := buffer[:end-offset]
		if _, err := file.ReadAt(chunk, int64(offset)); err != nil {
			return err
		}
		if !bytes.Equal(chunk, expected[offset:end]) {
			return fmt.Errorf("%w: staged file changed", errInvalidPackage)
		}
		offset = end
	}
	return nil
}

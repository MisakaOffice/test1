package winpackage

import (
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	sdkPublisher     = "Microsoft Corporation"
	catalogPublisher = "Microsoft Windows Hardware Compatibility Publisher"
)

var (
	kernel32      = syscall.NewLazyDLL("kernel32.dll")
	systemPath    = windowsDirectory("GetSystemDirectoryW")
	winTrustDLL   = syscall.NewLazyDLL(filepath.Join(systemPath, "wintrust.dll"))
	versionDLL    = syscall.NewLazyDLL(filepath.Join(systemPath, "version.dll"))
	verifyTrust   = winTrustDLL.NewProc("WinVerifyTrust")
	trustProvider = winTrustDLL.NewProc("WTHelperProvDataFromStateData")
	trustSignerAt = winTrustDLL.NewProc("WTHelperGetProvSignerFromChain")
	versionSize   = versionDLL.NewProc("GetFileVersionInfoSizeExW")
	versionInfo   = versionDLL.NewProc("GetFileVersionInfoExW")
	versionQuery  = versionDLL.NewProc("VerQueryValueW")
)

type trustFile struct {
	size         uint32
	path         *uint16
	handle       syscall.Handle
	knownSubject *syscall.GUID
}

type trustData struct {
	size              uint32
	policyData        uintptr
	sipData           uintptr
	uiChoice          uint32
	revocationChecks  uint32
	unionChoice       uint32
	file              *trustFile
	stateAction       uint32
	state             syscall.Handle
	urlReference      *uint16
	providerFlags     uint32
	uiContext         uint32
	signatureSettings uintptr
}

type trustSigner struct {
	size          uint32
	verifyAsOf    syscall.Filetime
	certCount     uint32
	leaf          *trustCert
	signerType    uint32
	signer        uintptr
	errorCode     uint32
	counterCount  uint32
	counterSigner uintptr
	chain         *syscall.CertChainContext
}

type trustCert struct {
	size uint32
	cert *syscall.CertContext
}

func verifyMicrosoftSignature(system, path string, file *os.File, publisher string) error {
	if system != systemPath || !localWindowsPath(systemPath) {
		return errSignatureUnavailable
	}
	for _, proc := range []*syscall.LazyProc{verifyTrust, trustProvider, trustSignerAt} {
		if err := proc.Find(); err != nil {
			return fmt.Errorf("%w: %w", errSignatureUnavailable, err)
		}
	}
	filePath, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	const (
		wtdUINone        = 2
		wtdChoiceFile    = 1
		wtdStateVerify   = 1
		wtdStateClose    = 2
		wtdCacheOnly     = 0x1000
		wtdDisableMD2MD4 = 0x2000
	)
	action := syscall.GUID{Data1: 0x00aac56b, Data2: 0xcd44, Data3: 0x11d0, Data4: [8]byte{0x8c, 0xc2, 0, 0xc0, 0x4f, 0xc2, 0x95, 0xee}}
	subject := trustFile{path: filePath, handle: syscall.Handle(file.Fd())}
	subject.size = uint32(unsafe.Sizeof(subject))
	data := trustData{
		uiChoice: wtdUINone, unionChoice: wtdChoiceFile, file: &subject,
		stateAction: wtdStateVerify, providerFlags: wtdCacheOnly | wtdDisableMD2MD4,
	}
	data.size = uint32(unsafe.Sizeof(data))
	result, _, _ := verifyTrust.Call(^uintptr(0), uintptr(unsafe.Pointer(&action)), uintptr(unsafe.Pointer(&data)))
	defer func() {
		data.stateAction = wtdStateClose
		verifyTrust.Call(^uintptr(0), uintptr(unsafe.Pointer(&action)), uintptr(unsafe.Pointer(&data)))
	}()
	if uint32(result) != 0 {
		return fmt.Errorf("%w: Authenticode trust status 0x%08x", errSignatureRejected, uint32(result))
	}
	providerData, _, _ := trustProvider.Call(uintptr(data.state))
	if providerData == 0 {
		return fmt.Errorf("%w: no Authenticode provider state", errSignatureRejected)
	}
	signerAddress, _, _ := trustSignerAt.Call(providerData, 0, 0, 0)
	if signerAddress == 0 {
		return fmt.Errorf("%w: no Authenticode signer", errSignatureRejected)
	}
	signer := *(**trustSigner)(unsafe.Pointer(&signerAddress))
	if signer.errorCode != 0 || signer.chain == nil || signer.certCount == 0 || signer.leaf == nil || signer.leaf.cert == nil {
		return fmt.Errorf("%w: no validated Authenticode chain", errSignatureRejected)
	}
	var policy syscall.CertChainPolicyPara
	var status syscall.CertChainPolicyStatus
	policy.Size = uint32(unsafe.Sizeof(policy))
	status.Size = uint32(unsafe.Sizeof(status))
	if err := syscall.CertVerifyCertificateChainPolicy(syscall.CERT_CHAIN_POLICY_MICROSOFT_ROOT, signer.chain, &policy, &status); err != nil {
		return fmt.Errorf("%w: Microsoft root policy: %w", errSignatureUnavailable, err)
	}
	if status.Error != 0 {
		return fmt.Errorf("%w: signer does not chain to a production Microsoft root", errSignatureRejected)
	}
	cert := signer.leaf.cert
	if cert.EncodedCert == nil || cert.Length == 0 || cert.Length > 1<<20 {
		return fmt.Errorf("%w: invalid publisher certificate", errSignatureRejected)
	}
	parsed, err := x509.ParseCertificate(unsafe.Slice(cert.EncodedCert, cert.Length))
	if err != nil || parsed.Subject.CommonName != publisher || len(parsed.Subject.Organization) != 1 || parsed.Subject.Organization[0] != sdkPublisher {
		return fmt.Errorf("%w: unexpected publisher (need %s)", errSignatureRejected, publisher)
	}
	return nil
}

func hasOriginalFilename(system, path, filename string) bool {
	if system != systemPath || !localWindowsPath(systemPath) {
		return false
	}
	for _, proc := range []*syscall.LazyProc{versionSize, versionInfo, versionQuery} {
		if proc.Find() != nil {
			return false
		}
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	const neutralVersion = 2
	var ignored uint32
	size, _, _ := versionSize.Call(neutralVersion, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&ignored)))
	if size == 0 || size > 1<<20 {
		return false
	}
	buffer := make([]byte, size)
	if ok, _, _ := versionInfo.Call(neutralVersion, uintptr(unsafe.Pointer(name)), 0, size, uintptr(unsafe.Pointer(&buffer[0]))); ok == 0 {
		return false
	}
	translations, size := queryVersion(buffer, `\VarFileInfo\Translation`)
	if translations == nil || size < 4 || size > 256 || size%4 != 0 {
		return false
	}
	data := unsafe.Slice((*byte)(translations), size)
	for offset := 0; offset < len(data); offset += 4 {
		language := binary.LittleEndian.Uint16(data[offset:])
		codePage := binary.LittleEndian.Uint16(data[offset+2:])
		key := fmt.Sprintf(`\StringFileInfo\%04x%04x\OriginalFilename`, language, codePage)
		value, units := queryVersion(buffer, key)
		if value != nil && units > 0 && units <= 260 &&
			strings.EqualFold(syscall.UTF16ToString(unsafe.Slice((*uint16)(value), units)), filename) {
			return true
		}
	}
	return false
}

func queryVersion(data []byte, key string) (unsafe.Pointer, uintptr) {
	name, _ := syscall.UTF16PtrFromString(key)
	var value unsafe.Pointer
	var size uint32
	if ok, _, _ := versionQuery.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&value)), uintptr(unsafe.Pointer(&size))); ok == 0 {
		return nil, 0
	}
	return value, uintptr(size)
}

func windowsDirectory(name string) string {
	proc := kernel32.NewProc(name)
	if err := proc.Find(); err != nil {
		return ""
	}
	buffer := make([]uint16, 32768)
	size, _, _ := proc.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if size == 0 || size >= uintptr(len(buffer)) {
		return ""
	}
	return syscall.UTF16ToString(buffer[:size])
}

func decodeWindowsPath(data []byte) string {
	units := make([]uint16, len(data)/2)
	for index := range units {
		units[index] = binary.LittleEndian.Uint16(data[index*2:])
	}
	if len(units) == 0 || units[len(units)-1] != 0 {
		return ""
	}
	for _, unit := range units[:len(units)-1] {
		if unit == 0 {
			return ""
		}
	}
	return syscall.UTF16ToString(units)
}

func localWindowsPath(path string) bool {
	volume := filepath.VolumeName(path)
	return len(volume) == 2 && volume[1] == ':' && filepath.IsAbs(path) && path == filepath.Clean(path) &&
		!strings.ContainsAny(path[2:], ":%\x00")
}

func unlinkedWindowsPath(path string) bool {
	if !localWindowsPath(path) {
		return false
	}
	volume, _ := syscall.UTF16PtrFromString(filepath.VolumeName(path) + `\`)
	getDriveType := kernel32.NewProc("GetDriveTypeW")
	if getDriveType.Find() != nil {
		return false
	}
	const driveFixed = 3
	if kind, _, _ := getDriveType.Call(uintptr(unsafe.Pointer(volume))); kind != driveFixed {
		return false
	}
	for {
		info, err := os.Lstat(path)
		if err != nil || isLink(info) {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return true
		}
		path = parent
	}
}

func lockedRegularFile(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	info, err := file.Stat()
	if err == nil {
		if !info.Mode().IsRegular() || isLink(info) || info.Size() == 0 {
			err = fmt.Errorf("%w: not an ordinary nonempty file", errInvalidPackage)
		} else {
			err = checkSingleLink(file, info)
		}
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

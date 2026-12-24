package datamount

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"clouddesktop/shared/cachelayout"
	"clouddesktop/shared/vhdhandoff"
	"clouddesktop/shared/vhdx"
)

const (
	vhdxDevice          = 3
	virtualAttachRW     = 0x00020000
	virtualDetach       = 0x00040000
	virtualGetInfo      = 0x00080000
	virtualNoParents    = 0x00000001
	attachNoDriveLetter = 0x00000002
	infoStorageType     = 6
	infoProviderSubtype = 7
	infoIsLoaded        = 13
)

var (
	virtualDiskAPI     = systemDLL("virtdisk.dll")
	openVirtualDisk    = virtualDiskAPI("OpenVirtualDisk")
	attachVirtualDisk  = virtualDiskAPI("AttachVirtualDisk")
	physicalPath       = virtualDiskAPI("GetVirtualDiskPhysicalPath")
	getVirtualDiskInfo = virtualDiskAPI("GetVirtualDiskInformation")
	detachVirtualDisk  = virtualDiskAPI("DetachVirtualDisk")
	convertDescriptor  = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	microsoftVendor, _ = vhdx.ParseGUID("ec984aec-a0f9-47e9-901f-71415a66345b")
)

type windowsBackend struct {
	config   configuration
	cache    boundCache
	revision *atomic.Uint64
	mapped   driveMapping
	resolved resolvedVolume
}

type windowsClaim struct {
	request selection
	file    *os.File
	paths   pinnedPaths
	expires int64
}

func (native *windowsBackend) readHandoff() (_ pendingClaim, err error) {
	cache, err := findCache(native.config.cachePARTUUID)
	if errors.Is(err, errVolumeNotReady) {
		return nil, errHandoffNotReady
	}
	if err != nil {
		return nil, fmt.Errorf("verify bound P4 volume: %w", err)
	}
	root := strings.TrimSuffix(cache.volume, `\`)
	control := root + `\` + filepath.FromSlash(cachelayout.Control)
	path := control + `\` + vhdhandoff.PendingName
	var paths pinnedPaths
	var file *os.File
	handoffOpened := false
	defer func() {
		if !handoffOpened {
			if file != nil {
				err = errors.Join(err, file.Close())
			}
			err = errors.Join(err, paths.close())
		}
	}()
	for _, directory := range []string{cache.volume, filepath.Dir(control), control} {
		if err := paths.directory(directory, directory); err != nil {
			if absent(err) && directory != cache.volume {
				return nil, nil
			}
			return nil, fmt.Errorf("verify P4 handoff directory: %w", err)
		}
	}
	handle, err := checkedObject(path, false, syscall.GENERIC_READ|deleteAccess, 0, path)
	if absent(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open exclusive handoff: %w", err)
	}
	file = os.NewFile(uintptr(handle), "personal disk handoff")
	if err := protectedACL(handle, ""); err != nil {
		return nil, fmt.Errorf("verify handoff ACL: %w", err)
	}
	data, err := readSmall(file)
	if err != nil {
		return nil, err
	}
	claim, err := vhdhandoff.Decode(data, native.config.key, time.Now())
	if err != nil {
		return nil, err
	}
	native.cache = cache
	handoffOpened = true
	return &windowsClaim{request: selection{cachePARTUUID: claim.CachePARTUUID, hostVolume: cache.volume, ownerID: claim.OwnerID,
		windowsSID: claim.WindowsSID, diskID: claim.DiskID, dataPARTUUID: claim.DataPARTUUID}, file: file, paths: paths, expires: claim.ExpiresUnix}, nil
}

func (claim *windowsClaim) selected() selection { return claim.request }

func (claim *windowsClaim) consume() error {
	now := time.Now()
	if claim.expires <= now.Unix() || claim.expires > now.Add(vhdhandoff.MaxLifetime).Unix() {
		return errors.New("handoff expired before claim")
	}
	deleteFile := byte(1)
	ok, _, err := setFileInfoProc.Call(claim.file.Fd(), fileDispositionInfo, uintptr(unsafe.Pointer(&deleteFile)), unsafe.Sizeof(deleteFile))
	if ok == 0 {
		return winError("SetFileInformationByHandle(FileDispositionInfo)", err)
	}
	return nil
}

func (claim *windowsClaim) close() error { return errors.Join(claim.file.Close(), claim.paths.close()) }

type windowsDisk struct {
	handle syscall.Handle
	sid    string
}

func (native *windowsBackend) openDisk(request selection) (_ virtualDisk, err error) {
	if !vhdhandoff.ValidOwner(request.ownerID) || !safeComponent(request.ownerID) || !vhdhandoff.ValidUUID(request.diskID) ||
		request.cachePARTUUID != native.config.cachePARTUUID || !validVolumeName(request.hostVolume) {
		return nil, errors.New("unsafe personal disk identity")
	}
	cache, err := findCache(request.cachePARTUUID)
	if err != nil {
		return nil, fmt.Errorf("recheck P4: %w", err)
	}
	if cache != native.cache || cache.volume != request.hostVolume {
		return nil, errors.New("P4 binding changed after handoff")
	}
	root := strings.TrimSuffix(cache.volume, `\`)
	data := root + `\` + filepath.FromSlash(cachelayout.UserData)
	ownerDirectory := data + `\` + request.ownerID
	path := ownerDirectory + `\` + request.diskID + `.vhdx`
	var paths pinnedPaths
	var disk *windowsDisk
	defer func() {
		err = errors.Join(err, paths.close())
		if err != nil && disk != nil {
			err = errors.Join(err, disk.close())
		}
	}()
	for _, directory := range []string{cache.volume, filepath.Dir(data), data, ownerDirectory} {
		if err := paths.directory(directory, directory); err != nil {
			return nil, fmt.Errorf("verify personal disk directory: %w", err)
		}
	}
	file, err := checkedObject(path, false, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, path)
	if err != nil {
		return nil, fmt.Errorf("verify selected VHDX file: %w", err)
	}
	paths = append(paths, file)
	if err := protectedACL(file, ""); err != nil {
		return nil, fmt.Errorf("verify selected VHDX ACL: %w", err)
	}
	zone, err := openPath(path+`:Zone.Identifier`, fileReadAttributes, fileShareAll, syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err == nil {
		return nil, errors.Join(errors.New("personal disk has a Windows Zone.Identifier; refusing to attach"), syscall.CloseHandle(zone))
	}
	if !absent(err) {
		return nil, fmt.Errorf("cannot check personal disk trust mark: %w", err)
	}
	info, err := vhdx.Inspect(path)
	if err != nil {
		return nil, fmt.Errorf("inspect VHDX before opening: %w", err)
	}
	if info.HasParent || info.Parent != nil || info.HasPendingLog() {
		return nil, errors.New("personal VHDX is differencing or needs log recovery")
	}
	disk, err = openStandaloneVHDX(path)
	if err != nil {
		return nil, err
	}
	disk.sid = request.windowsSID
	return disk, nil
}

type virtualStorageType struct {
	device uint32
	vendor vhdx.GUID
}

func openStandaloneVHDX(path string) (_ *windowsDisk, err error) {
	address, err := openVirtualDisk.address()
	if err != nil {
		return nil, err
	}
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	storage := virtualStorageType{device: vhdxDevice, vendor: microsoftVendor}
	parameters := [8]uint32{1, 1}
	var handle syscall.Handle
	status, _, _ := syscall.SyscallN(address, uintptr(unsafe.Pointer(&storage)), uintptr(unsafe.Pointer(ptr)),
		virtualAttachRW|virtualDetach|virtualGetInfo, virtualNoParents, uintptr(unsafe.Pointer(&parameters[0])), uintptr(unsafe.Pointer(&handle)))
	if err := statusError("OpenVirtualDisk", status); err != nil {
		return nil, err
	}
	disk := &windowsDisk{handle: handle}
	defer func() {
		if err != nil {
			err = errors.Join(err, disk.close())
		}
	}()
	data, err := disk.info(infoStorageType)
	if err != nil {
		return nil, err
	}
	if data.device != vhdxDevice || data.vendor != microsoftVendor {
		return nil, errors.New("Windows provider did not identify a Microsoft VHDX")
	}
	data, err = disk.info(infoProviderSubtype)
	if err != nil {
		return nil, err
	}
	if data.device != 2 && data.device != 3 {
		return nil, errors.New("Windows provider did not identify a standalone VHDX")
	}
	data, err = disk.info(infoIsLoaded)
	if err != nil {
		return nil, err
	}
	if data.device != 0 {
		return nil, errors.New("personal VHDX is already loaded")
	}
	return disk, nil
}

func (disk *windowsDisk) info(version uint32) (virtualStorageType, error) {
	address, err := getVirtualDiskInfo.address()
	if err != nil {
		return virtualStorageType{}, err
	}
	result := struct {
		version, pad uint32
		value        virtualStorageType
		_            [100]uint32
	}{version: version}
	size := uint32(unsafe.Sizeof(result))
	var used uint32
	status, _, _ := syscall.SyscallN(address, uintptr(disk.handle), uintptr(unsafe.Pointer(&size)),
		uintptr(unsafe.Pointer(&result)), uintptr(unsafe.Pointer(&used)))
	if err := statusError("GetVirtualDiskInformation", status); err != nil {
		return virtualStorageType{}, err
	}
	minimum := uint32(12)
	if version == infoStorageType {
		minimum = 28
	}
	if result.version != version || size < minimum || size > uint32(unsafe.Sizeof(result)) ||
		(used != 0 && (used < minimum || used > uint32(unsafe.Sizeof(result)))) {
		return virtualStorageType{}, errors.New("invalid virtual disk provider information")
	}
	return result.value, nil
}

func (disk *windowsDisk) attach() error {
	address, err := attachVirtualDisk.address()
	if err != nil {
		return err
	}
	parameters := [2]uint32{1, 0}
	if !vhdhandoff.ValidSID(disk.sid) {
		return errors.New("cannot authorize attached device for an invalid Windows SID")
	}
	sddl, _ := syscall.UTF16PtrFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x00000100;;;" + disk.sid + ")")
	var descriptor syscall.Handle
	ok, _, callErr := convertDescriptor.Call(uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&descriptor)), 0)
	if ok == 0 {
		return winError("ConvertStringSecurityDescriptorToSecurityDescriptorW", callErr)
	}
	defer syscall.LocalFree(descriptor)
	status, _, _ := syscall.SyscallN(address, uintptr(disk.handle), uintptr(descriptor), attachNoDriveLetter, 0, uintptr(unsafe.Pointer(&parameters[0])), 0)
	return statusError("AttachVirtualDisk(NO_DRIVE_LETTER)", status)
}

func (disk *windowsDisk) attachedDevice() (string, error) {
	address, err := physicalPath.address()
	if err != nil {
		return "", err
	}
	var path [128]uint16
	size := uint32(unsafe.Sizeof(path))
	status, _, _ := syscall.SyscallN(address, uintptr(disk.handle), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&path[0])))
	if err := statusError("GetVirtualDiskPhysicalPath", status); err != nil {
		return "", err
	}
	device := syscall.UTF16ToString(path[:])
	if _, err := physicalDriveNumber(device); err != nil {
		return "", err
	}
	return device, nil
}

func (disk *windowsDisk) detach() error {
	address, err := detachVirtualDisk.address()
	if err != nil {
		return err
	}
	status, _, _ := syscall.SyscallN(address, uintptr(disk.handle), 0, 0)
	return statusError("DetachVirtualDisk", status)
}

func (disk *windowsDisk) close() error { return syscall.CloseHandle(disk.handle) }

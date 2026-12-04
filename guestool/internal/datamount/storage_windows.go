package datamount

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"clouddesktop/guestool/internal/vhdhandoff"
	"clouddesktop/guestool/internal/vhdx"
)

const (
	getDriveLayout       = 0x00070050
	getStorageNumber     = 0x002d1080
	queryStorageProperty = 0x002d1400
	getVolumeExtents     = 0x00560000
	storageDiskType      = 7
	winNoMoreItems       = syscall.Errno(259)
	volumeDirty          = 0x00090078
)

var (
	setupAPI              = systemDLL("setupapi.dll")
	getClassDevices       = setupAPI("SetupDiGetClassDevsW")
	enumDeviceInterface   = setupAPI("SetupDiEnumDeviceInterfaces")
	getInterfaceDetail    = setupAPI("SetupDiGetDeviceInterfaceDetailW")
	destroyDeviceInfoList = setupAPI("SetupDiDestroyDeviceInfoList")
	firstVolumeProc       = kernel32.NewProc("FindFirstVolumeW")
	nextVolumeProc        = kernel32.NewProc("FindNextVolumeW")
	closeVolumeProc       = kernel32.NewProc("FindVolumeClose")
	driveTypeProc         = kernel32.NewProc("GetDriveTypeW")
	volumeInformationProc = kernel32.NewProc("GetVolumeInformationW")
	volumePathsProc       = kernel32.NewProc("GetVolumePathNamesForVolumeNameW")
	diskInterfaceGUID, _  = vhdx.ParseGUID("53f56307-b6bf-11d0-94f2-00a0c91efb8b")
	errVolumeNotReady     = errors.New("volume is not ready")
)

func storageNumber(handle syscall.Handle) (uint32, error) {
	data, err := ioctl(handle, getStorageNumber, nil, make([]byte, 12))
	if err != nil {
		return 0, err
	}
	if len(data) != 12 || binary.LittleEndian.Uint32(data) != storageDiskType || binary.LittleEndian.Uint32(data[4:]) == ^uint32(0) {
		return 0, errors.New("not a numbered disk device")
	}
	return binary.LittleEndian.Uint32(data[4:]), nil
}

func diskLayout(handle syscall.Handle) (gptLayout, error) {
	for size := 4096; size <= 1<<20; size *= 2 {
		data, err := ioctl(handle, getDriveLayout, nil, make([]byte, size))
		if errors.Is(err, syscall.ERROR_INSUFFICIENT_BUFFER) || errors.Is(err, syscall.ERROR_MORE_DATA) {
			continue
		}
		if err != nil {
			return gptLayout{}, err
		}
		return parseGPTLayout(data)
	}
	return gptLayout{}, errors.New("GPT layout exceeds supported size")
}

func volumeExtent(path string) (diskExtent, error) {
	handle, err := openPath(strings.TrimSuffix(path, `\`), 0, fileShareAll, 0)
	if err != nil {
		return diskExtent{}, err
	}
	defer syscall.CloseHandle(handle)
	data, err := ioctl(handle, getVolumeExtents, nil, make([]byte, 32))
	if err != nil {
		return diskExtent{}, err
	}
	if len(data) != 32 || binary.LittleEndian.Uint32(data) != 1 {
		return diskExtent{}, errors.New("volume does not have one disk extent")
	}
	return diskExtent{disk: binary.LittleEndian.Uint32(data[8:]), start: binary.LittleEndian.Uint64(data[16:]), length: binary.LittleEndian.Uint64(data[24:])}, nil
}

func validVolumeName(path string) bool {
	id, ok := strings.CutPrefix(path, `\\?\Volume{`)
	return ok && strings.HasSuffix(id, `}\`) && vhdhandoff.ValidUUID(strings.ToLower(strings.TrimSuffix(id, `}\`)))
}

func volumeNames() ([]string, error) {
	var buffer [128]uint16
	search, _, err := firstVolumeProc.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if syscall.Handle(search) == syscall.InvalidHandle {
		return nil, winError("FindFirstVolumeW", err)
	}
	defer closeVolumeProc.Call(search)
	var volumes []string
	seen := make(map[string]bool)
	for len(volumes) < 4096 {
		path := syscall.UTF16ToString(buffer[:])
		key := strings.ToLower(path)
		if !validVolumeName(path) || seen[key] {
			return nil, errors.New("volume enumeration returned an invalid or duplicate name")
		}
		seen[key] = true
		volumes = append(volumes, path)
		ok, _, err := nextVolumeProc.Call(search, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
		if ok == 0 {
			if errors.Is(err, syscall.ERROR_NO_MORE_FILES) {
				return volumes, nil
			}
			return nil, winError("FindNextVolumeW", err)
		}
	}
	return nil, errors.New("too many volumes for safe identification")
}

func isFixedNTFS(path string) error {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	kind, _, _ := driveTypeProc.Call(uintptr(unsafe.Pointer(ptr)))
	if kind != 3 {
		return errors.New("volume is not a local fixed drive")
	}
	var buffer [32]uint16
	var flags uint32
	ok, _, err := volumeInformationProc.Call(uintptr(unsafe.Pointer(ptr)), 0, 0, 0, 0, uintptr(unsafe.Pointer(&flags)),
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if ok == 0 {
		return winError("GetVolumeInformationW", err)
	}
	const persistentACLs = 0x8
	const volumeReadOnly = 0x00080000
	if syscall.UTF16ToString(buffer[:]) != "NTFS" || flags&persistentACLs == 0 || flags&volumeReadOnly != 0 {
		return errors.New("volume is not writable NTFS with ACLs")
	}
	return nil
}

func cleanNTFS(path string) (err error) {
	handle, err := openPath(strings.TrimSuffix(path, `\`), syscall.GENERIC_READ, fileShareAll, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, syscall.CloseHandle(handle)) }()
	data, err := ioctl(handle, volumeDirty, nil, make([]byte, 4))
	if err != nil {
		return err
	}
	if len(data) != 4 || binary.LittleEndian.Uint32(data)&3 != 0 {
		return errors.New("NTFS volume is dirty or requires an upgrade")
	}
	return nil
}

func noVisibleMounts(path string) error {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var count uint32
	var buffer [2]uint16
	ok, _, callErr := volumePathsProc.Call(uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), uintptr(unsafe.Pointer(&count)))
	if ok == 0 {
		return winError("verify new volume has no drive letters or mounted folders", callErr)
	}
	if buffer[0] != 0 {
		return errors.New("attached data volume already has a drive letter or mounted folder")
	}
	return nil
}

func volumeForExtent(want diskExtent) (string, error) {
	volumes, err := volumeNames()
	if err != nil {
		return "", err
	}
	var found string
	for _, volume := range volumes {
		extent, err := volumeExtent(volume)
		if err != nil || extent != want {
			continue
		}
		if found != "" {
			return "", errors.New("multiple volume names match the exact disk extent")
		}
		found = volume
	}
	if found == "" {
		return "", errVolumeNotReady
	}
	return found, nil
}

type discoveredDisk struct {
	number uint32
	layout gptLayout
}

func diskInterfacePaths() (_ []string, err error) {
	getClass, err := getClassDevices.address()
	if err != nil {
		return nil, err
	}
	enumInterface, err := enumDeviceInterface.address()
	if err != nil {
		return nil, err
	}
	getDetail, err := getInterfaceDetail.address()
	if err != nil {
		return nil, err
	}
	destroyList, err := destroyDeviceInfoList.address()
	if err != nil {
		return nil, err
	}
	list, _, callErr := syscall.SyscallN(getClass, uintptr(unsafe.Pointer(&diskInterfaceGUID)), 0, 0, 0x12)
	if syscall.Handle(list) == syscall.InvalidHandle {
		return nil, winError("SetupDiGetClassDevsW", callErr)
	}
	defer syscall.SyscallN(destroyList, list)
	var paths []string
	for index := 0; index < 4096; index++ {
		entry := struct {
			size     uint32
			class    vhdx.GUID
			flags    uint32
			reserved uintptr
		}{}
		entry.size = uint32(unsafe.Sizeof(entry))
		ok, _, callErr := syscall.SyscallN(enumInterface, list, 0, uintptr(unsafe.Pointer(&diskInterfaceGUID)), uintptr(index), uintptr(unsafe.Pointer(&entry)))
		if ok == 0 {
			if errors.Is(callErr, winNoMoreItems) {
				return paths, nil
			}
			return nil, winError("SetupDiEnumDeviceInterfaces", callErr)
		}
		var needed uint32
		ok, _, callErr = syscall.SyscallN(getDetail, list, uintptr(unsafe.Pointer(&entry)), 0, 0, uintptr(unsafe.Pointer(&needed)), 0)
		if ok != 0 || !errors.Is(callErr, syscall.ERROR_INSUFFICIENT_BUFFER) || needed < 8 || needed > 8192 || needed%2 != 0 {
			return nil, winError("measure disk interface path", callErr)
		}
		detail := make([]uint16, needed/2)
		detail[0] = 8
		ok, _, callErr = syscall.SyscallN(getDetail, list, uintptr(unsafe.Pointer(&entry)), uintptr(unsafe.Pointer(&detail[0])), uintptr(needed), 0, 0)
		if ok == 0 {
			return nil, winError("SetupDiGetDeviceInterfaceDetailW", callErr)
		}
		path := syscall.UTF16ToString(detail[2:])
		if !strings.HasPrefix(path, `\\?\`) {
			return nil, errors.New("invalid disk interface path")
		}
		paths = append(paths, path)
	}
	return nil, errors.New("too many disk interfaces for safe identification")
}

func gptDisks() ([]discoveredDisk, error) {
	paths, err := diskInterfacePaths()
	if err != nil {
		return nil, err
	}
	var disks []discoveredDisk
	seen := make(map[uint32]gptLayout)
	for _, path := range paths {
		disk, err := inspectDiskInterface(path)
		if errors.Is(err, errNotGPT) || errors.Is(err, syscall.Errno(21)) || errors.Is(err, syscall.Errno(1112)) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("cannot identify all present disk interfaces: %w", err)
		}
		if existing, found := seen[disk.number]; found {
			if existing.id != disk.layout.id || !slices.Equal(existing.partitions, disk.layout.partitions) {
				return nil, errors.New("disk number identifies conflicting GPT layouts")
			}
			continue
		}
		seen[disk.number] = disk.layout
		disks = append(disks, disk)
	}
	return disks, nil
}

func inspectDiskInterface(path string) (disk discoveredDisk, err error) {
	handle, err := openPath(path, 0, fileShareAll, 0)
	if err != nil {
		return disk, err
	}
	defer func() { err = errors.Join(err, syscall.CloseHandle(handle)) }()
	disk.number, err = storageNumber(handle)
	if err != nil {
		return disk, err
	}
	disk.layout, err = diskLayout(handle)
	return disk, err
}

func physicalDisk(number uint32) string {
	return physicalDrivePrefix + strconv.FormatUint(uint64(number), 10)
}

func physicalCache(disk discoveredDisk) error {
	handle, err := openPath(physicalDisk(disk.number), 0, fileShareAll, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)
	verified, err := diskLayout(handle)
	if err != nil || verified.id != disk.layout.id {
		return errors.New("P4 physical disk identity changed")
	}
	data, err := ioctl(handle, queryStorageProperty, make([]byte, 12), make([]byte, 4096))
	if err != nil {
		return err
	}
	if len(data) < 36 || binary.LittleEndian.Uint32(data[4:]) > uint32(len(data)) || data[10] != 0 {
		return errors.New("P4 does not have a fixed local storage descriptor")
	}
	switch binary.LittleEndian.Uint32(data[28:]) {
	case 1, 3, 8, 10, 11, 17, 19:
		return nil
	default:
		return errors.New("P4 is not on supported fixed local hardware storage")
	}
}

type boundCache struct {
	volume string
	extent diskExtent
	diskID vhdx.GUID
}

func findCache(partition string) (boundCache, error) {
	disks, err := gptDisks()
	if err != nil {
		return boundCache{}, err
	}
	var match diskExtent
	var selected discoveredDisk
	for _, disk := range disks {
		for _, part := range disk.layout.partitions {
			if !strings.EqualFold(part.id.String(), partition) {
				continue
			}
			if match.length != 0 {
				return boundCache{}, errors.New("P4 GPT identity is ambiguous or not a writable basic data partition")
			}
			match = disk.layout.cachePartition(partition, disk.number)
			if match.length == 0 {
				return boundCache{}, errors.New("configured PARTUUID is not the writable P4 of a CloudOS single-disk layout")
			}
			selected = disk
		}
	}
	if match.length == 0 {
		return boundCache{}, errVolumeNotReady
	}
	for _, disk := range disks {
		if disk.number != selected.number && disk.layout.id == selected.layout.id {
			return boundCache{}, errors.New("P4 disk GUID is duplicated")
		}
	}
	if err := physicalCache(selected); err != nil {
		return boundCache{}, err
	}
	volume, err := volumeForExtent(match)
	if err != nil {
		return boundCache{}, err
	}
	if err := isFixedNTFS(volume); err != nil {
		return boundCache{}, err
	}
	if err := cleanNTFS(volume); err != nil {
		return boundCache{}, fmt.Errorf("verify P4 NTFS state: %w", err)
	}
	return boundCache{volume: volume, extent: match, diskID: selected.layout.id}, nil
}

type resolvedVolume struct {
	name   string
	extent diskExtent
}

func (native *windowsBackend) resolveVolume(device, partition, sid string) (string, error) {
	native.resolved = resolvedVolume{}
	number, err := physicalDriveNumber(device)
	if err != nil {
		return "", err
	}
	if number == native.cache.extent.disk {
		return "", errors.New("attached device resolves to the P4 host disk")
	}
	attached, err := inspectDiskInterface(device)
	if err != nil || attached.number != number {
		return "", fmt.Errorf("cannot identify attached data disk: %w", errors.Join(err, errors.New("unexpected disk identity")))
	}
	want := attached.layout.onlyDataPartition(partition, number)
	if want.length == 0 {
		return "", errors.New("attached VHDX lacks the one signed basic GPT data partition")
	}
	disks, err := gptDisks()
	if err != nil {
		return "", err
	}
	confirmed := false
	for _, disk := range disks {
		if disk.number == number {
			confirmed = disk.layout.id == attached.layout.id && disk.layout.onlyDataPartition(partition, number) == want
			continue
		}
		if disk.layout.id == attached.layout.id {
			return "", errors.New("attached GPT disk GUID is duplicated")
		}
		for _, part := range disk.layout.partitions {
			if strings.EqualFold(part.id.String(), partition) {
				return "", errors.New("attached GPT partition GUID is duplicated")
			}
		}
	}
	if !confirmed {
		return "", errors.New("cannot independently confirm attached disk in device enumeration")
	}
	for attempt := 0; attempt < 12; attempt++ {
		volume, err := volumeForExtent(want)
		if errors.Is(err, errVolumeNotReady) {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		if err != nil {
			return "", err
		}
		if err := isFixedNTFS(volume); err != nil {
			return "", err
		}
		if err := cleanNTFS(volume); err != nil {
			return "", fmt.Errorf("verify attached NTFS state: %w", err)
		}
		if err := noVisibleMounts(volume); err != nil {
			return "", err
		}
		root, err := checkedObject(volume, true, 0, fileShareAll, volume)
		if err != nil {
			return "", err
		}
		if err := errors.Join(protectedACL(root, sid), syscall.CloseHandle(root)); err != nil {
			return "", fmt.Errorf("data volume root ACL: %w", err)
		}
		native.resolved = resolvedVolume{name: volume, extent: want}
		return volume, nil
	}
	return "", errVolumeNotReady
}

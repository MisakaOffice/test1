package vhdxprep

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	ioDiskLayout    = 0x00070050
	ioDiskSize      = 0x0007405c
	ioDiskWritable  = 0x00070024
	ioDiskAttrs     = 0x000700f0
	ioStorageDevice = 0x002d1080
	ioStorageQuery  = 0x002d1400
	ioExtents       = 0x00560000
	fsVolumeDirty   = 0x00090078
	fileShare       = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE
	fileAttrs       = syscall.FILE_ATTRIBUTE_NORMAL
	fileReadAttrs   = 0x80
	readOnlyVolume  = 0x00080000
)

var (
	kernel                = syscall.NewLazyDLL("kernel32.dll")
	advapi                = syscall.NewLazyDLL("advapi32.dll")
	volumeGUIDPattern     = regexp.MustCompile(`(?i)^\\\\\?\\Volume\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\}\\$`)
	ntVolumePattern       = regexp.MustCompile(`(?i)^\\Device\\HarddiskVolume[0-9]+$`)
	physicalDrivePattern  = regexp.MustCompile(`(?i)^PhysicalDrive(0|[1-9][0-9]{0,8})$`)
	ntPhysicalDiskPattern = regexp.MustCompile(`(?i)^\\Device\\Harddisk(0|[1-9][0-9]{0,8})\\DR[0-9]+$`)
)

func utf16Ptr(text string) *uint16 {
	ptr, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		panic(err)
	}
	return ptr
}

func queryDosDevice(name string) ([]string, error) {
	buffer := make([]uint16, 1<<16)
	var argument *uint16
	if name != "" {
		argument = utf16Ptr(name)
	}
	count, _, err := kernel.NewProc("QueryDosDeviceW").Call(uintptr(unsafe.Pointer(argument)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if count == 0 || count > uintptr(len(buffer)) {
		return nil, fmt.Errorf("query DOS device %q: %w", name, err)
	}
	var names []string
	for offset := 0; offset < int(count) && buffer[offset] != 0; {
		end := offset
		for end < int(count) && buffer[end] != 0 {
			end++
		}
		names = append(names, syscall.UTF16ToString(buffer[offset:end]))
		offset = end + 1
	}
	return names, nil
}

func getDriveName(drive string, allowRemovable bool) (volumeName, error) {
	root := utf16Ptr(drive + `\`)
	driveType, _, _ := kernel.NewProc("GetDriveTypeW").Call(uintptr(unsafe.Pointer(root)))
	if driveType != 3 && !(allowRemovable && driveType == 2) {
		return volumeName{}, fmt.Errorf("%s is not a fixed local volume", drive)
	}
	target, err := queryDosDevice(drive)
	if err != nil || len(target) != 1 || !ntVolumePattern.MatchString(target[0]) {
		return volumeName{}, fmt.Errorf("%s is not a direct hard-disk volume (aliases and shadow copies are not supported)", drive)
	}
	var guid [64]uint16
	ret, _, err := kernel.NewProc("GetVolumeNameForVolumeMountPointW").Call(uintptr(unsafe.Pointer(root)), uintptr(unsafe.Pointer(&guid[0])), uintptr(len(guid)))
	if ret == 0 {
		return volumeName{}, fmt.Errorf("get volume GUID of %s: %w", drive, err)
	}
	name := syscall.UTF16ToString(guid[:])
	if !volumeGUIDPattern.MatchString(name) || !validGUID(name[11:47]) {
		return volumeName{}, fmt.Errorf("invalid volume GUID returned for %s", drive)
	}
	resolved, err := queryDosDevice(name[4 : len(name)-1])
	if err != nil || len(resolved) != 1 || !strings.EqualFold(resolved[0], target[0]) {
		return volumeName{}, fmt.Errorf("%s does not match the direct GUID volume device", drive)
	}
	return volumeName{drive: drive, device: target[0], guidRoot: name}, nil
}

func openHandle(path string, access, share, disposition, flags uint32) (syscall.Handle, error) {
	handle, err := syscall.CreateFile(utf16Ptr(path), access, share, nil, disposition, flags, 0)
	if err != nil {
		return syscall.InvalidHandle, fmt.Errorf("open %s: %w", path, err)
	}
	return handle, nil
}

func ioctl(handle syscall.Handle, code uint32, input []byte, capacity int) ([]byte, error) {
	var in, out *byte
	if len(input) != 0 {
		in = &input[0]
	}
	buffer := make([]byte, capacity)
	if len(buffer) != 0 {
		out = &buffer[0]
	}
	var size uint32
	if err := syscall.DeviceIoControl(handle, code, in, uint32(len(input)), out, uint32(len(buffer)), &size, nil); err != nil {
		return nil, err
	}
	if size > uint32(len(buffer)) {
		return nil, errors.New("Windows returned an invalid device information size")
	}
	return buffer[:size], nil
}

type mountedVolume struct {
	volumeName
	loc       extent
	partIndex uint32
	fs        string
	flags     uint32
}

func mounted(drive string, allowRemovable bool) (mountedVolume, error) {
	volume, err := getDriveName(drive, allowRemovable)
	if err != nil {
		return mountedVolume{}, err
	}
	device, err := openHandle(strings.TrimSuffix(volume.guidRoot, `\`), syscall.GENERIC_READ, fileShare, syscall.OPEN_EXISTING, fileAttrs)
	if err != nil {
		return mountedVolume{}, err
	}
	defer syscall.CloseHandle(device)
	value, err := ioctl(device, ioExtents, nil, 32)
	if err != nil || len(value) < 32 || le.Uint32(value) != 1 {
		return mountedVolume{}, fmt.Errorf("%s must have exactly one disk extent: %v", drive, err)
	}
	loc := extent{disk: le.Uint32(value[8:]), start: le.Uint64(value[16:]), length: le.Uint64(value[24:])}
	if loc.start == 0 || loc.start >= 1<<63 || loc.length == 0 || loc.length >= 1<<63-loc.start {
		return mountedVolume{}, fmt.Errorf("invalid extent for %s", drive)
	}
	number, err := ioctl(device, ioStorageDevice, nil, 12)
	if err != nil || len(number) != 12 || le.Uint32(number) != 7 || le.Uint32(number[4:]) != loc.disk {
		return mountedVolume{}, fmt.Errorf("cannot bind %s to its mounted disk device: %v", drive, err)
	}
	var fs [32]uint16
	var flags uint32
	result, _, err := kernel.NewProc("GetVolumeInformationW").Call(uintptr(unsafe.Pointer(utf16Ptr(volume.guidRoot))), 0, 0, 0, 0, uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Pointer(&fs[0])), uintptr(len(fs)))
	if result == 0 {
		return mountedVolume{}, fmt.Errorf("resolve filesystem of %s: %w", drive, err)
	}
	return mountedVolume{volumeName: volume, loc: loc, partIndex: le.Uint32(number[8:]), fs: syscall.UTF16ToString(fs[:]), flags: flags}, nil
}

func (volume mountedVolume) checkCleanNTFS() error {
	if volume.fs != "NTFS" {
		return fmt.Errorf("%s is not NTFS", volume.drive)
	}
	handle, err := openHandle(strings.TrimSuffix(volume.guidRoot, `\`), syscall.GENERIC_READ, fileShare, syscall.OPEN_EXISTING, fileAttrs)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)
	data, err := ioctl(handle, fsVolumeDirty, nil, 4)
	if err != nil || len(data) != 4 || le.Uint32(data) != 0 {
		return fmt.Errorf("%s is dirty or Windows could not prove it is clean: %v", volume.drive, err)
	}
	return nil
}

func diskHandle(number uint32) (syscall.Handle, error) {
	if number > 999999999 {
		return syscall.InvalidHandle, errors.New("invalid Windows disk number")
	}
	name := "PhysicalDrive" + strconv.FormatUint(uint64(number), 10)
	resolved, err := queryDosDevice(name)
	if err != nil || len(resolved) != 1 {
		return syscall.InvalidHandle, fmt.Errorf("cannot identify direct disk device %s: %v", name, err)
	}
	match := ntPhysicalDiskPattern.FindStringSubmatch(resolved[0])
	if match == nil || match[1] != name[len("PhysicalDrive"):] {
		return syscall.InvalidHandle, fmt.Errorf("refusing a redirected disk device %s", name)
	}
	handle, err := openHandle(`\\.\`+name, syscall.GENERIC_READ, fileShare, syscall.OPEN_EXISTING, fileAttrs)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	data, err := ioctl(handle, ioStorageDevice, nil, 12)
	if err != nil || len(data) != 12 || le.Uint32(data) != 7 || le.Uint32(data[4:]) != number ||
		(le.Uint32(data[8:]) != 0 && le.Uint32(data[8:]) != ^uint32(0)) {
		syscall.CloseHandle(handle)
		return syscall.InvalidHandle, fmt.Errorf("%s did not yield the expected whole disk object: %v", name, err)
	}
	return handle, nil
}

func layoutData(handle syscall.Handle) ([]byte, error) {
	return ioctl(handle, ioDiskLayout, nil, 48+128*144)
}

func diskLayoutOf(handle syscall.Handle) (diskLayout, error) {
	data, err := layoutData(handle)
	if err != nil {
		return diskLayout{}, err
	}
	return parseGPT(data)
}

func verifyInternalDisk(handle syscall.Handle) error {
	data, err := ioctl(handle, ioStorageQuery, make([]byte, 12), 4096)
	if err != nil || len(data) < 36 || le.Uint32(data[4:]) < 36 || le.Uint32(data[4:]) > uint32(len(data)) || data[10] != 0 {
		return fmt.Errorf("target disk is removable or storage identity is unavailable: %v", err)
	}
	const busSCSI, busATA, busRAID, busSAS, busSATA, busNVMe = 1, 3, 8, 10, 11, 17
	switch le.Uint32(data[28:]) {
	case busSCSI, busATA, busRAID, busSAS, busSATA, busNVMe:
		return nil
	default:
		return fmt.Errorf("unsupported target disk bus type: %d", le.Uint32(data[28:]))
	}
}

func diskBytes(handle syscall.Handle) (uint64, error) {
	data, err := ioctl(handle, ioDiskSize, nil, 8)
	if err != nil || len(data) != 8 || le.Uint64(data) == 0 || le.Uint64(data) >= 1<<63 {
		return 0, fmt.Errorf("cannot verify disk size: %v", err)
	}
	return le.Uint64(data), nil
}

func physicalDisks(visit func(uint32) error) error {
	names, err := queryDosDevice("")
	if err != nil {
		return err
	}
	for _, name := range names {
		match := physicalDrivePattern.FindStringSubmatch(name)
		if match != nil {
			var number uint32
			for _, digit := range match[1] {
				number = number*10 + uint32(digit-'0')
			}
			if err := visit(number); err != nil {
				return err
			}
		}
	}
	return nil
}

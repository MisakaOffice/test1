package vhdxprep

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

type virtualAPI struct{ library *syscall.DLL }

func loadVirtualAPI() (virtualAPI, error) {
	const loadLibrarySearchSystem32 = 0x0800
	handle, _, err := kernel.NewProc("LoadLibraryExW").Call(uintptr(unsafe.Pointer(utf16Ptr("virtdisk.dll"))), 0, loadLibrarySearchSystem32)
	if handle == 0 {
		return virtualAPI{}, fmt.Errorf("load the WinPE Virtual Disk API from System32: %w", err)
	}
	return virtualAPI{library: &syscall.DLL{Handle: syscall.Handle(handle), Name: "virtdisk.dll"}}, nil
}

func (api virtualAPI) open(path string) (syscall.Handle, error) {
	open, err := api.library.FindProc("OpenVirtualDisk")
	if err != nil {
		return syscall.InvalidHandle, err
	}
	storage := struct {
		device uint32
		vendor syscall.GUID
	}{3, syscall.GUID{Data1: 0xec984aec, Data2: 0xa0f9, Data3: 0x47e9, Data4: [8]byte{0x90, 0x1f, 0x71, 0x41, 0x5a, 0x66, 0x34, 0x5b}}}
	const openVersion1, readWriteDepth = 1, 0
	parameters := [8]uint32{openVersion1, readWriteDepth}
	const getInfoAndDetachAccess = 0x00080000 | 0x00040000
	var handle syscall.Handle
	status, _, _ := open.Call(uintptr(unsafe.Pointer(&storage)), uintptr(unsafe.Pointer(utf16Ptr(path))), getInfoAndDetachAccess, 0, uintptr(unsafe.Pointer(&parameters[0])), uintptr(unsafe.Pointer(&handle)))
	if status != 0 {
		return syscall.InvalidHandle, fmt.Errorf("open VHDX read-only with the Windows provider: %w", syscall.Errno(status))
	}
	return handle, nil
}

func (api virtualAPI) info(handle syscall.Handle, version uint32) ([]byte, error) {
	get, err := api.library.FindProc("GetVirtualDiskInformation")
	if err != nil {
		return nil, err
	}
	buffer := make([]byte, 8192)
	le.PutUint32(buffer, version)
	size := uint32(len(buffer))
	var used uint32
	status, _, _ := get.Call(uintptr(handle), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&used)))
	if status != 0 {
		return nil, fmt.Errorf("get VHDX information (class %d): %w", version, syscall.Errno(status))
	}
	if used < 12 || used > uint32(len(buffer)) {
		return nil, errors.New("unexpected VHDX information size")
	}
	return buffer[:used], nil
}

func (api virtualAPI) attachedDisk(handle syscall.Handle) (uint32, error) {
	get, err := api.library.FindProc("GetVirtualDiskPhysicalPath")
	if err != nil {
		return 0, err
	}
	var data [128]uint16
	size := uint32(2 * len(data))
	status, _, _ := get.Call(uintptr(handle), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&data[0])))
	if status != 0 {
		return 0, fmt.Errorf("the exact active.vhdx must already be attached in WinPE: %w", syscall.Errno(status))
	}
	path := syscall.UTF16ToString(data[:])
	if !strings.HasPrefix(path, `\\.\`) || !physicalDrivePattern.MatchString(path[4:]) {
		return 0, errors.New("Virtual Disk API did not return one physical disk object for the child")
	}
	match := physicalDrivePattern.FindStringSubmatch(path[4:])
	index, err := strconv.ParseUint(match[1], 10, 32)
	return uint32(index), err
}

func (api virtualAPI) verifyParent(child, base syscall.Handle, expectedBase string, expectedVolume volumeName) (uint64, error) {
	const informationSize, informationID, informationParent, informationParentID, informationSubtype, informationPhysicalSector = 1, 2, 3, 4, 7, 10
	kind, err := api.info(base, informationSubtype)
	if err != nil || le.Uint32(kind[8:]) != 2 {
		return 0, fmt.Errorf("expected a fixed-size Microsoft VHDX base: %v", err)
	}
	kind, err = api.info(child, informationSubtype)
	if err != nil || le.Uint32(kind[8:]) != 4 {
		return 0, fmt.Errorf("active disk must be a Microsoft VHDX differencing child: %v", err)
	}
	baseID, err := api.info(base, informationID)
	if err != nil || len(baseID) < 24 || !validGUID(guidFromDisk(baseID[8:])) {
		return 0, fmt.Errorf("cannot resolve Microsoft base identifier: %v", err)
	}
	parentID, err := api.info(child, informationParentID)
	if err != nil || len(parentID) < 24 || guidFromDisk(parentID[8:]) != guidFromDisk(baseID[8:]) {
		return 0, fmt.Errorf("Microsoft VHDX provider returned a different parent identifier: %v", err)
	}
	location, err := api.info(child, informationParent)
	if err != nil || len(location) < 14 || le.Uint32(location[8:]) == 0 {
		return 0, fmt.Errorf("Microsoft VHDX provider cannot resolve the parent: %v", err)
	}
	var units []uint16
	for offset := 12; offset+2 <= len(location); offset += 2 {
		units = append(units, le.Uint16(location[offset:]))
	}
	resolved := syscall.UTF16ToString(units)
	if !expectedVolume.matchesParent(resolved, expectedBase) {
		return 0, fmt.Errorf("Microsoft VHDX provider resolved an unexpected base path: %q", resolved)
	}
	baseSize, err := api.info(base, informationSize)
	if err != nil || len(baseSize) < 32 {
		return 0, fmt.Errorf("cannot read parent geometry: %v", err)
	}
	childSize, err := api.info(child, informationSize)
	if err != nil || len(childSize) < 32 {
		return 0, fmt.Errorf("cannot read child geometry: %v", err)
	}
	size := le.Uint64(childSize[8:])
	sector := le.Uint32(childSize[28:])
	if size == 0 || size >= 1<<63 || size != le.Uint64(baseSize[8:]) || sector != le.Uint32(baseSize[28:]) || (sector != 512 && sector != 4096) || size%uint64(sector) != 0 {
		return 0, errors.New("VHDX effective size or sector geometry does not match the verified base")
	}
	basePhysical, err := api.info(base, informationPhysicalSector)
	if err != nil {
		return 0, err
	}
	childPhysical, err := api.info(child, informationPhysicalSector)
	if err != nil {
		return 0, err
	}
	physicalSector := le.Uint32(basePhysical[8:])
	if (physicalSector != 512 && physicalSector != 4096) || physicalSector != le.Uint32(childPhysical[8:]) {
		return 0, errors.New("VHDX physical sector size does not match the verified base")
	}
	return size, nil
}

func (volume volumeName) matchesParent(resolved, relative string) bool {
	for _, prefix := range []string{volume.drive, `\\?\` + volume.drive, `\??\` + volume.drive,
		strings.TrimSuffix(volume.guidRoot, `\`), `\??\` + strings.TrimSuffix(volume.guidRoot[4:], `\`), volume.device} {
		if strings.EqualFold(resolved, prefix+relative) {
			return true
		}
	}
	return false
}

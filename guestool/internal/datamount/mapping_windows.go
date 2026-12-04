package datamount

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

const (
	driveLetter = `D:`
	driveRoot   = `D:\`
	mountDevice = `\\.\MountPointManager`
	deletePoint = 0x006dc004
	queryUnique = 0x004d0000
)

var (
	queryDosDeviceProc = kernel32.NewProc("QueryDosDeviceW")
	setMountPointProc  = kernel32.NewProc("SetVolumeMountPointW")
	volumeNameProc     = kernel32.NewProc("GetVolumeNameForVolumeMountPointW")
	getLogicalDrives   = kernel32.NewProc("GetLogicalDrives")
	mprAPI             = systemDLL("mpr.dll")
	wnetGetConnection  = mprAPI("WNetGetConnectionW")
)

type driveMapping struct {
	volume, target string
	unique         []byte
}

func dosDevice(name string) (string, error) {
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return "", err
	}
	var buffer [4096]uint16
	count, _, callErr := queryDosDeviceProc.Call(uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if count == 0 {
		if errors.Is(callErr, syscall.ERROR_FILE_NOT_FOUND) {
			return "", nil
		}
		return "", winError("QueryDosDeviceW", callErr)
	}
	target := syscall.UTF16ToString(buffer[:count])
	if target == "" {
		return "", errors.New("invalid DOS device target")
	}
	return target, nil
}

func noDDrive() error {
	target, err := dosDevice(driveLetter)
	if err != nil {
		return err
	}
	mask, _, callErr := getLogicalDrives.Call()
	if mask == 0 {
		return winError("GetLogicalDrives", callErr)
	}
	if target != "" || mask&(1<<3) != 0 {
		return errors.New("D: is occupied")
	}
	return nil
}

func noRememberedDDrive() error {
	address, err := wnetGetConnection.address()
	if err != nil {
		return err
	}
	letter, _ := syscall.UTF16PtrFromString(driveLetter)
	var buffer [512]uint16
	length := uint32(len(buffer))
	status, _, _ := syscall.SyscallN(address, uintptr(unsafe.Pointer(letter)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&length)))
	if status == 2250 {
		return nil
	}
	if status == 0 || status == 1201 || status == 234 {
		return errors.New("D: is occupied or reserved by a user network mapping")
	}
	return statusError("WNetGetConnectionW", status)
}

func (native *windowsBackend) driveFree(active session) error {
	if err := noDDrive(); err != nil {
		return err
	}
	return asSessionUser(active, func() error {
		if err := noDDrive(); err != nil {
			return err
		}
		return noRememberedDDrive()
	})
}

func deviceForVolume(volume string) (string, error) {
	if !validVolumeName(volume) {
		return "", errors.New("invalid verified volume name")
	}
	name := strings.TrimSuffix(strings.TrimPrefix(volume, `\\?\`), `\`)
	target, err := dosDevice(name)
	if err != nil {
		return "", err
	}
	if !isDiskVolumeDevice(target) {
		return "", errors.New("volume name does not resolve to a local disk volume device")
	}
	return target, nil
}

func volumeUniqueID(volume string) (_ []byte, err error) {
	handle, err := openPath(strings.TrimSuffix(volume, `\`), 0, fileShareAll, 0)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, syscall.CloseHandle(handle)) }()
	data, err := ioctl(handle, queryUnique, nil, make([]byte, 4098))
	if err != nil {
		return nil, err
	}
	if len(data) < 3 {
		return nil, errors.New("missing mount manager volume identity")
	}
	count := int(binary.LittleEndian.Uint16(data))
	if count == 0 || count > len(data)-2 {
		return nil, errors.New("invalid mount manager volume identity")
	}
	return data[2 : 2+count], nil
}

func (native *windowsBackend) confirmVolume(name string) error {
	if native.resolved.name != name {
		return errors.New("no verified identity for this volume")
	}
	current, err := volumeExtent(name)
	if err != nil {
		return err
	}
	return verifyVolumeExtent(native.resolved.extent, current)
}

func (native *windowsBackend) mapDrive(volume string) error {
	if err := native.confirmVolume(volume); err != nil {
		return err
	}
	target, err := deviceForVolume(volume)
	if err != nil {
		return err
	}
	if err := noDDrive(); err != nil {
		return err
	}
	if err := noVisibleMounts(volume); err != nil {
		return err
	}
	unique, err := volumeUniqueID(volume)
	if err != nil {
		return fmt.Errorf("verify exact volume unique ID: %w", err)
	}
	if err := noDDrive(); err != nil {
		return err
	}
	drive, _ := syscall.UTF16PtrFromString(driveRoot)
	ptr, _ := syscall.UTF16PtrFromString(volume)
	ok, _, callErr := setMountPointProc.Call(uintptr(unsafe.Pointer(drive)), uintptr(unsafe.Pointer(ptr)))
	if ok == 0 {
		return winError("SetVolumeMountPointW(D:)", callErr)
	}
	native.mapped = driveMapping{volume: volume, target: target, unique: unique}
	return nil
}

func (native *windowsBackend) verifyDrive(active session, volume string) error {
	if native.mapped.volume != volume || native.mapped.target == "" {
		return errors.New("D: is not owned by this attachment")
	}
	if err := native.confirmVolume(volume); err != nil {
		return err
	}
	if err := checkDrive(native.mapped); err != nil {
		return err
	}
	unique, err := volumeUniqueID(volume)
	if err != nil || !bytes.Equal(unique, native.mapped.unique) {
		return errors.Join(err, errors.New("D: volume unique ID changed"))
	}
	return asSessionUser(active, func() error {
		if err := checkDrive(native.mapped); err != nil {
			return err
		}
		return noRememberedDDrive()
	})
}

func checkDrive(mapping driveMapping) error {
	target, err := dosDevice(driveLetter)
	if err != nil {
		return err
	}
	if !strings.EqualFold(target, mapping.target) {
		return errors.New("D: did not resolve to the exact attached device")
	}
	drive, _ := syscall.UTF16PtrFromString(driveRoot)
	var buffer [128]uint16
	ok, _, callErr := volumeNameProc.Call(uintptr(unsafe.Pointer(drive)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if ok == 0 {
		return winError("GetVolumeNameForVolumeMountPointW(D:)", callErr)
	}
	if !strings.EqualFold(syscall.UTF16ToString(buffer[:]), mapping.volume) {
		return errors.New("D: did not resolve to the exact attached volume")
	}
	return nil
}

func (native *windowsBackend) unmapDrive(volume string) (err error) {
	mapping := native.mapped
	native.mapped = driveMapping{}
	if mapping.volume != volume || mapping.target == "" {
		return errors.New("refusing to remove an unowned D: mapping")
	}
	current, err := dosDevice(driveLetter)
	if err != nil {
		return err
	}
	if current == "" || !strings.EqualFold(current, mapping.target) {
		return nil
	}
	handle, err := openPath(mountDevice, syscall.GENERIC_READ|syscall.GENERIC_WRITE, fileShareAll, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, syscall.CloseHandle(handle)) }()
	input, err := removeMountRequest(mapping.target, mapping.unique)
	if err != nil {
		return err
	}
	if _, err := ioctl(handle, deletePoint, input, make([]byte, 8192)); err != nil {
		return fmt.Errorf("remove only the owned D: mount manager point: %w", err)
	}
	remaining, err := dosDevice(driveLetter)
	if err != nil {
		return err
	}
	if strings.EqualFold(remaining, mapping.target) {
		return errors.New("owned D: mapping is still present")
	}
	return nil
}

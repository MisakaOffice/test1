package vhdxprep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"clouddesktop/cloudos/core/internal/factorynative"
)

const (
	maximumAllowed     = 0x02000000
	readControl        = 0x00020000
	ownerGroupDACL     = 7
	fileSecurityObject = 1
	maxDescriptor      = 1 << 17
	maxACLBackup       = 2 << 20
)

type savedFactoryACL struct {
	factoryACLObject
	Descriptor []byte `json:"owner_group_dacl_descriptor"`
}

type factoryACLBackup struct {
	Version       int                `json:"version"`
	ProfileSHA256 string             `json:"profile_sha256"`
	MachineUUID   string             `json:"machine_uuid"`
	DiskGUID      string             `json:"disk_guid"`
	CachePartUUID string             `json:"cache_partuuid"`
	Volume        string             `json:"volume"`
	VolumeSerial  string             `json:"volume_serial"`
	Objects       [5]savedFactoryACL `json:"objects"`
}

func protectFactoryCache(ctx context.Context, config Config) (Result, error) {
	target := &windowsTarget{config: config}
	defer target.close()
	system, err := systemDirectory()
	if err != nil {
		return Result{}, err
	}
	target.system = system
	if err := requireFactoryAdministrator(); err != nil {
		return Result{}, err
	}
	if target.source, err = peMedia(); err != nil {
		return Result{}, err
	}
	for _, path := range []string{config.FactoryProfile, config.BackupDir} {
		if !strings.EqualFold(path[:2], target.source.drive) {
			return Result{}, errors.New("profile and backup directory must be on the positively identified WinPE source volume")
		}
	}
	if strings.EqualFold(config.ESP, system[:2]) || strings.EqualFold(config.Cache, system[:2]) {
		return Result{}, errors.New("refusing the active Windows PE drive")
	}
	if target.esp, err = mounted(config.ESP, false); err != nil {
		return Result{}, err
	}
	if target.cache, err = mounted(config.Cache, false); err != nil {
		return Result{}, err
	}
	if target.esp.loc.disk != target.cache.loc.disk || target.esp.fs != "FAT32" || target.cache.fs != "NTFS" || target.cache.flags&readOnlyVolume != 0 ||
		target.source.flags&readOnlyVolume != 0 {
		return Result{}, errors.New("requires a FAT32 ESP and writable NTFS WINCACHE on the same physical target disk, plus writable backup media")
	}
	if target.cache.loc.disk == target.source.loc.disk {
		return Result{}, errors.New("refusing the WinPE source disk as an ACL target")
	}
	enrolled, err := loadFactoryEnrollment(target, config)
	if err != nil {
		return Result{}, err
	}
	if config.Apply && !strings.EqualFold(config.ConfirmDisk, enrolled.DiskGUID) {
		return Result{}, errors.New("--confirm-disk does not match the authenticated factory registration")
	}
	target.config.DiskGUID, target.config.ESPPartUUID, target.config.CachePartUUID = enrolled.DiskGUID, enrolled.ESPPartUUID, enrolled.CachePartUUID
	machine, err := factoryMachineUUID()
	if err != nil || machine != enrolled.MachineUUID {
		return Result{}, fmt.Errorf("WinPE SMBIOS UUID does not match the factory registration: %v", err)
	}
	if _, err := validateFactoryTarget(ctx, target); err != nil {
		return Result{}, err
	}
	boundLayout := target.physicalLayout
	mutex, err := lockFactoryACL(enrolled.DiskGUID)
	if err != nil {
		return Result{}, err
	}
	defer syscall.CloseHandle(mutex)
	backupDir, err := checkedTree(target.source.volumeName, config.BackupDir[2:], true, false, fileReadAttrs, fileShare, target.pin)
	if err != nil {
		return Result{}, fmt.Errorf("verify existing backup directory: %w", err)
	}
	target.pin(backupDir)
	backupName := `\factory-acl-` + enrolled.DiskGUID + `.json`
	if config.Apply {
		if _, err := syscall.GetFileAttributes(utf16Ptr(backupDir.path + backupName)); !missing(err) {
			return Result{}, fmt.Errorf("backup name exists or cannot be checked; use a new reviewed backup directory: %v", err)
		}
	}
	var objects [5]checkedPath
	var original, desired [5]accessState
	var saved [5]savedFactoryACL
	serial, err := factoryVolumeSerial(target.cache)
	if err != nil {
		return Result{}, err
	}
	if err := target.verifyUnencrypted(ctx); err != nil {
		return Result{}, err
	}
	for index, name := range factoryACLPaths {
		access := uint32(readControl | fileReadAttrs)
		if config.Apply {
			access = maximumAllowed
		} else if index >= 3 {
			access |= syscall.GENERIC_READ
		}
		entry, err := checkPath(volumePath(target.cache.volumeName, name), index < 3, true, access, syscall.FILE_SHARE_READ)
		if err != nil {
			return Result{}, err
		}
		target.pin(entry)
		objects[index] = entry
		if entry.info.VolumeSerialNumber != serial || fileIdentity(entry.info) == 0 {
			return Result{}, fmt.Errorf("%s does not match the exact WINCACHE NTFS volume identity", name)
		}
		for _, previous := range objects[:index] {
			if fileIdentity(entry.info) == fileIdentity(previous.info) {
				return Result{}, errors.New("factory paths alias the same NTFS file ID")
			}
		}
		state, raw, err := readFactoryAccess(entry.handle)
		if err != nil {
			return Result{}, fmt.Errorf("read ACL for %s: %w", name, err)
		}
		if state.Owner != "S-1-5-18" && state.Owner != "S-1-5-32-544" {
			return Result{}, fmt.Errorf("%s owner %q is not SYSTEM or BUILTIN\\Administrators; refusing to take ownership", name, state.Owner)
		}
		original[index], desired[index] = state, protectedFactoryAccess(state.Owner)
		saved[index] = savedFactoryACL{factoryACLObject{name, fmt.Sprintf("%016x", fileIdentity(entry.info)), state.Owner, state.matches(desired[index])}, raw}
	}
	active, err := checkPath(volumePath(target.cache.volumeName, ActivePath), false, true, fileReadAttrs, syscall.FILE_SHARE_READ)
	if err != nil {
		return Result{}, fmt.Errorf("verify separate active child without changing it: %w", err)
	}
	target.pin(active)
	if active.info.VolumeSerialNumber != serial || fileIdentity(active.info) == 0 {
		return Result{}, errors.New("active child does not have a distinct WINCACHE NTFS identity")
	}
	for _, entry := range objects {
		if fileIdentity(entry.info) == fileIdentity(active.info) {
			return Result{}, errors.New("active child aliases a protected object")
		}
	}
	for index, digest := range [2][32]byte{enrolled.BaseSHA256, enrolled.BlankSHA256} {
		entry := objects[index+3]
		limit := uint64(64 << 40)
		if index == 1 {
			limit = 32 << 20
		}
		if entry.fileSize() < 4<<20 || entry.fileSize() > limit {
			return Result{}, fmt.Errorf("%s is outside the enrolled VHDX size policy", entry.path)
		}
		if err := hashPinnedFactoryImage(ctx, entry, digest); err != nil {
			return Result{}, fmt.Errorf("authenticate %s: %w", entry.path, err)
		}
	}
	verifyTarget := func() error {
		actual, err := validateFactoryTarget(ctx, target)
		if err != nil {
			return err
		}
		if !sameFactoryLayout(boundLayout, actual) {
			return errors.New("physical GPT layout changed during factory maintenance")
		}
		currentSerial, err := factoryVolumeSerial(target.cache)
		if err != nil || serial != currentSerial {
			return fmt.Errorf("WINCACHE volume serial changed: %v", err)
		}
		return nil
	}
	if err := verifyTarget(); err != nil {
		return Result{}, err
	}
	report := &FactoryACLResult{MachineUUID: machine, Volume: target.cache.guidRoot, BackupVolume: target.source.guidRoot}
	for index, record := range saved {
		report.Objects[index] = record.factoryACLObject
	}
	if config.Apply {
		backup := factoryACLBackup{1, config.ProfileSHA256, machine, enrolled.DiskGUID, enrolled.CachePartUUID,
			target.cache.guidRoot, fmt.Sprintf("%08x", serial), saved}
		report.Backup = backupDir.path + backupName
		if err := changeFactoryDACLs(ctx, original, desired, func() error {
			if err := verifyPinnedFactoryObject(backupDir); err != nil {
				return err
			}
			backupPin, err := writeFactoryACLBackup(report.Backup, backup)
			if err != nil {
				return err
			}
			target.receiptPins = append(target.receiptPins, backupPin)
			return verifyTarget()
		}, aclOperations{
			finalize: verifyTarget,
			read: func(index int) (accessState, error) {
				if err := verifyPinnedFactoryObject(objects[index]); err != nil {
					return accessState{}, err
				}
				access, descriptor, err := readFactoryAccess(objects[index].handle)
				if err == nil && access.matches(desired[index]) {
					err = factorynative.CheckWindowsReadOnlyDescriptor(descriptor)
				}
				return access, err
			},
			set: func(index int, access accessState) error {
				if err := verifyPinnedFactoryObject(objects[index]); err != nil {
					return err
				}
				return setFactoryDACL(objects[index].handle, access)
			},
		}); err != nil {
			return Result{}, fmt.Errorf("factory ACL maintenance stopped (backup path %s): %w", report.Backup, err)
		}
		report.Verified = true
	}
	return Result{Operation: ProtectFactory, DryRun: !config.Apply, DiskGUID: enrolled.DiskGUID, ESPPartUUID: enrolled.ESPPartUUID,
		CachePartUUID: enrolled.CachePartUUID, FactoryACL: report}, nil
}

func loadFactoryEnrollment(target *windowsTarget, config Config) (factorynative.Enrollment, error) {
	entry, err := checkedTree(target.source.volumeName, config.FactoryProfile[2:], false, true, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, target.pin)
	if err != nil {
		return factorynative.Enrollment{}, err
	}
	file := os.NewFile(uintptr(entry.handle), entry.path)
	defer file.Close()
	if entry.fileSize() > 8192 {
		return factorynative.Enrollment{}, errors.New("factory enrollment exceeds 8192 bytes")
	}
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return factorynative.Enrollment{}, err
	}
	return trustedFactoryProfile(data, config.ProfileSHA256)
}

func validateFactoryTarget(ctx context.Context, target *windowsTarget) (diskLayout, error) {
	if err := ctx.Err(); err != nil {
		return diskLayout{}, err
	}
	for _, expected := range []mountedVolume{target.esp, target.cache, target.source} {
		actual, err := mounted(expected.drive, expected.drive == target.source.drive)
		if err != nil || actual != expected {
			return diskLayout{}, fmt.Errorf("mounted volume mapping changed or is unreadable: %s: %v", expected.drive, err)
		}
	}
	if err := target.inspectPhysical(); err != nil {
		return diskLayout{}, err
	}
	if err := target.checkBootSource(); err != nil {
		return diskLayout{}, err
	}
	if err := target.cache.checkCleanNTFS(); err != nil {
		return diskLayout{}, err
	}
	if err := distinctDiskIdentities(map[uint32]diskLayout{target.cache.loc.disk: target.physicalLayout}); err != nil {
		return diskLayout{}, err
	}
	return target.physicalLayout, nil
}

func sameFactoryLayout(before, after diskLayout) bool {
	if before.id != after.id || len(before.parts) != len(after.parts) {
		return false
	}
	for index, part := range before.parts {
		if part != after.parts[index] {
			return false
		}
	}
	return true
}

func factoryVolumeSerial(cache mountedVolume) (uint32, error) {
	var label, filesystem [64]uint16
	var serial uint32
	result, _, err := kernel.NewProc("GetVolumeInformationW").Call(uintptr(unsafe.Pointer(utf16Ptr(cache.guidRoot))),
		uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)), uintptr(unsafe.Pointer(&serial)), 0, 0, uintptr(unsafe.Pointer(&filesystem[0])), uintptr(len(filesystem)))
	if result == 0 || serial == 0 || syscall.UTF16ToString(label[:]) != "WINCACHE" || syscall.UTF16ToString(filesystem[:]) != "NTFS" {
		return 0, fmt.Errorf("cannot verify exact WINCACHE label, NTFS type and volume serial: %v", err)
	}
	return serial, nil
}

func factoryMachineUUID() (string, error) {
	const rawSMBIOS = 0x52534d42
	query := kernel.NewProc("GetSystemFirmwareTable")
	size, _, err := query.Call(rawSMBIOS, 0, 0, 0)
	if size < 8 || size > 1<<20 {
		return "", fmt.Errorf("cannot read bounded Windows SMBIOS data: %v", err)
	}
	buffer := make([]byte, size)
	read, _, err := query.Call(rawSMBIOS, 0, uintptr(unsafe.Pointer(&buffer[0])), size)
	if read != size {
		return "", fmt.Errorf("cannot read exact Windows SMBIOS data: %v", err)
	}
	return smbiosUUID(buffer)
}

func requireFactoryAdministrator() error {
	sid, err := syscall.StringToSid("S-1-5-32-544")
	if err != nil {
		return err
	}
	var member uint32
	ret, _, err := advapi.NewProc("CheckTokenMembership").Call(0, uintptr(unsafe.Pointer(sid)), uintptr(unsafe.Pointer(&member)))
	if ret == 0 || member != 1 {
		return fmt.Errorf("requires an elevated WinPE administrator token: %v", err)
	}
	return nil
}

func lockFactoryACL(disk string) (syscall.Handle, error) {
	mutex, _, err := kernel.NewProc("CreateMutexW").Call(0, 1, uintptr(unsafe.Pointer(utf16Ptr(`Global\CloudOS-Factory-ACL-`+disk))))
	if mutex == 0 || errors.Is(err, syscall.ERROR_ALREADY_EXISTS) {
		if mutex != 0 {
			syscall.CloseHandle(syscall.Handle(mutex))
		}
		return 0, fmt.Errorf("could not exclude concurrent factory ACL maintenance: %v", err)
	}
	return syscall.Handle(mutex), nil
}

func fileIdentity(info syscall.ByHandleFileInformation) uint64 {
	return uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
}

func verifyPinnedFactoryObject(path checkedPath) error {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(path.handle, &info); err != nil {
		return err
	}
	actual, err := finalPath(path.handle)
	isDirectory := path.info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0
	if err != nil || !strings.EqualFold(actual, path.path) || info.VolumeSerialNumber != path.info.VolumeSerialNumber ||
		fileIdentity(info) != fileIdentity(path.info) || info.FileAttributes != path.info.FileAttributes ||
		(!isDirectory && (info.FileSizeHigh != path.info.FileSizeHigh || info.FileSizeLow != path.info.FileSizeLow ||
			info.NumberOfLinks != path.info.NumberOfLinks || info.LastWriteTime != path.info.LastWriteTime)) {
		return fmt.Errorf("pinned factory object changed at %s: %v", path.path, err)
	}
	return nil
}

func hashPinnedFactoryImage(ctx context.Context, entry checkedPath, digest [32]byte) error {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return err
	}
	var duplicate syscall.Handle
	if err := syscall.DuplicateHandle(process, entry.handle, process, &duplicate, 0, false, 2); err != nil {
		return err
	}
	file := os.NewFile(uintptr(duplicate), entry.path)
	return errors.Join(verifyFactoryImage(ctx, file, int64(entry.fileSize()), digest), file.Close(), verifyPinnedFactoryObject(entry))
}

func readFactoryAccess(handle syscall.Handle) (accessState, []byte, error) {
	var descriptor *byte
	var owner *syscall.SID
	status, _, _ := advapi.NewProc("GetSecurityInfo").Call(uintptr(handle), fileSecurityObject, ownerGroupDACL, uintptr(unsafe.Pointer(&owner)),
		0, 0, 0, uintptr(unsafe.Pointer(&descriptor)))
	if status != 0 || descriptor == nil || owner == nil {
		return accessState{}, nil, fmt.Errorf("GetSecurityInfo failed: status %d", status)
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(descriptor))))
	length, _, _ := advapi.NewProc("GetSecurityDescriptorLength").Call(uintptr(unsafe.Pointer(descriptor)))
	if length < 20 || length > maxDescriptor {
		return accessState{}, nil, errors.New("security descriptor exceeds size policy")
	}
	data := bytes.Clone(unsafe.Slice(descriptor, int(length)))
	offset := int(le.Uint32(data[16:]))
	control := le.Uint16(data[2:])
	if data[0] != 1 || control&0x8004 != 0x8004 || offset < 20 || offset > len(data)-8 {
		return accessState{}, nil, errors.New("refusing absent, null, or malformed DACL")
	}
	acl := data[offset:]
	size := int(le.Uint16(acl[2:]))
	if size < 8 || size > len(acl) {
		return accessState{}, nil, errors.New("unexpected DACL size")
	}
	ownerText, err := owner.String()
	return accessState{ownerText, bytes.Clone(acl[:size]), control&0x1000 != 0}, data, err
}

func setFactoryDACL(handle syscall.Handle, access accessState) error {
	const (
		daclInformation = 4
		protectedDACL   = 0x80000000
		unprotectedDACL = 0x20000000
	)
	flags := uintptr(daclInformation | unprotectedDACL)
	if access.Protected {
		flags = daclInformation | protectedDACL
	}
	if len(access.DACL) < 8 {
		return errors.New("refusing invalid DACL")
	}
	// MAXIMUM_ALLOWED handles suppress SetSecurityInfo inheritance propagation,
	// including when an original unprotected DACL is restored.
	status, _, _ := advapi.NewProc("SetSecurityInfo").Call(uintptr(handle), fileSecurityObject, flags, 0, 0, uintptr(unsafe.Pointer(&access.DACL[0])), 0)
	if status != 0 {
		return syscall.Errno(status)
	}
	return nil
}

func writeFactoryACLBackup(path string, backup factoryACLBackup) (*os.File, error) {
	data, err := json.Marshal(backup)
	if err != nil || len(data) > maxACLBackup {
		return nil, fmt.Errorf("cannot encode bounded ACL backup: %v", err)
	}
	if err := writeNewAtomic(path, data); err != nil {
		return nil, err
	}
	entry, err := checkPath(path, false, false, syscall.GENERIC_READ, syscall.FILE_SHARE_READ)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(entry.handle), entry.path)
	actual, err := io.ReadAll(io.LimitReader(file, maxACLBackup+1))
	if err != nil || !bytes.Equal(data, actual) {
		return nil, errors.Join(fmt.Errorf("ACL backup readback did not match: %v", err), file.Close())
	}
	return file, nil
}

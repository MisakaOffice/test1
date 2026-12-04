package vhdxprep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

type windowsTarget struct {
	config                      Config
	system                      string
	esp, cache, windows, source mountedVolume
	physicalLayout, childLayout diskLayout
	virtual                     virtualAPI
	baseHandle, childHandle     syscall.Handle
	base                        *os.File
	active                      *os.File
	logical                     *os.File
	activeSize, logicalSize     uint64
	pins                        []checkedPath
	receiptPins                 []*os.File
	lock                        syscall.Handle
}

func (target *windowsTarget) pin(entry checkedPath) { target.pins = append(target.pins, entry) }

func (target *windowsTarget) close() {
	for _, file := range target.receiptPins {
		file.Close()
	}
	if target.logical != nil {
		target.logical.Close()
	}
	if target.childHandle != 0 {
		syscall.CloseHandle(target.childHandle)
	}
	if target.baseHandle != 0 {
		syscall.CloseHandle(target.baseHandle)
	}
	if target.virtual.library != nil {
		target.virtual.library.Release()
	}
	if target.active != nil {
		target.active.Close()
	}
	if target.base != nil {
		target.base.Close()
	}
	for index := len(target.pins) - 1; index >= 0; index-- {
		target.pins[index].close()
	}
	if target.lock != 0 {
		syscall.CloseHandle(target.lock)
	}
}

func (target *windowsTarget) inspect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var err error
	if target.system, err = systemDirectory(); err != nil {
		return err
	}
	for _, drive := range []string{target.config.ESP, target.config.Cache, target.config.Windows} {
		if strings.EqualFold(drive, target.system[:2]) {
			return errors.New("refusing the active Windows PE drive")
		}
	}
	if target.source, err = peMedia(); err != nil {
		return err
	}
	if target.esp, err = mounted(target.config.ESP, false); err != nil {
		return fmt.Errorf("verify ESP: %w", err)
	}
	if target.cache, err = mounted(target.config.Cache, false); err != nil {
		return fmt.Errorf("verify WINCACHE: %w", err)
	}
	if target.windows, err = mounted(target.config.Windows, false); err != nil {
		return fmt.Errorf("verify the attached offline Windows volume: %w", err)
	}
	if target.esp.loc.disk != target.cache.loc.disk || target.esp.fs != "FAT32" || target.cache.fs != "NTFS" ||
		target.esp.flags&readOnlyVolume != 0 || target.cache.flags&readOnlyVolume != 0 {
		return errors.New("requires a writable FAT32 ESP and writable NTFS WINCACHE on the same physical disk")
	}
	if target.windows.fs != "NTFS" || target.windows.loc.disk == target.esp.loc.disk || target.windows.loc.disk == target.source.loc.disk ||
		target.windows.flags&readOnlyVolume == 0 {
		return errors.New("Windows must be a read-only NTFS volume on an attached disk, not a physical target or WinPE source volume")
	}
	if err := target.inspectPhysical(); err != nil {
		return err
	}
	if err := target.cache.checkCleanNTFS(); err != nil {
		return err
	}
	if err := target.checkBootSource(); err != nil {
		return err
	}
	control, err := checkedTree(target.cache.volumeName, `\CloudOS\Control`, true, false, fileReadAttrs, fileShare, target.pin)
	if err != nil {
		return fmt.Errorf("the Linux deployment must already have a safe P4 CloudOS Control directory: %w", err)
	}
	target.pin(control)
	if err := target.inspectVHDX(); err != nil {
		return err
	}
	if err := target.verifyReadOnlyWindows(); err != nil {
		return err
	}
	if err := target.checkDistinctIdentities(); err != nil {
		return err
	}
	return target.verifyUnencrypted(ctx)
}

func (target *windowsTarget) inspectPhysical() error {
	if target.esp.loc.disk == target.source.loc.disk || target.cache.loc.disk == target.source.loc.disk {
		return errors.New("refusing any target on the WinPE source disk")
	}
	handle, err := diskHandle(target.esp.loc.disk)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)
	if err := verifyInternalDisk(handle); err != nil {
		return err
	}
	layout, err := diskLayoutOf(handle)
	if err != nil {
		return err
	}
	if err := validateTargetLayout(layout, target.esp.loc, target.cache.loc, target.config); err != nil {
		return err
	}
	bytes, err := diskBytes(handle)
	if err != nil {
		return err
	}
	for _, part := range layout.parts {
		if part.start+part.length > bytes {
			return errors.New("target GPT partition ends outside the actual disk")
		}
		if (part.number == 1 && !devicePartitionMatches(target.esp, part)) ||
			(part.number == 4 && !devicePartitionMatches(target.cache, part)) {
			return errors.New("mounted ESP/WINCACHE device number disagrees with its GPT partition")
		}
	}
	target.physicalLayout = layout
	return nil
}

func devicePartitionMatches(volume mountedVolume, part partition) bool {
	return volume.partIndex == 0 || volume.partIndex == ^uint32(0) || volume.partIndex == part.number
}

func (target *windowsTarget) checkBootSource() error {
	bootPart, err := currentFirmwarePartition()
	if err != nil {
		return err
	}
	handle, err := diskHandle(target.source.loc.disk)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)
	sourceLayout, err := diskLayoutOf(handle)
	if err != nil {
		return fmt.Errorf("WinPE source must be on the same independently identified GPT disk as its UEFI boot partition: %w", err)
	}
	var sourceESP, sourceExtent bool
	for _, part := range sourceLayout.parts {
		if part.id == bootPart.id && part.kind == espType && part.number == bootPart.number {
			for _, sector := range []uint64{512, 4096} {
				if part.start%sector == 0 && part.length%sector == 0 && part.start/sector == bootPart.start && part.length/sector == bootPart.length {
					sourceESP = true
				}
			}
		}
		if part.start == target.source.loc.start && part.length == target.source.loc.length && devicePartitionMatches(target.source, part) {
			sourceExtent = true
		}
	}
	if !sourceESP || !sourceExtent || sourceLayout.id == target.physicalLayout.id {
		return errors.New("active firmware ESP and WinPE source not proven to be on the same non-target disk")
	}
	return nil
}

func (target *windowsTarget) inspectVHDX() error {
	cacheName := target.cache.volumeName
	file, err := checkedTree(cacheName, ActivePath, false, true, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, target.pin)
	if err != nil {
		return fmt.Errorf("open immutable active child: %w", err)
	}
	target.active = os.NewFile(uintptr(file.handle), file.path)
	target.activeSize = file.fileSize()
	baseRelative := target.config.basePath()
	base, err := checkedTree(cacheName, baseRelative, false, true, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, target.pin)
	if err != nil {
		return fmt.Errorf("open immutable base: %w", err)
	}
	target.base = os.NewFile(uintptr(base.handle), base.path)
	if err := checkMotW(file.path); err != nil {
		return err
	}
	if err := checkMotW(base.path); err != nil {
		return err
	}
	parentID, err := dataWriteGUID(target.base)
	if err != nil {
		return fmt.Errorf("verify base header: %w", err)
	}
	if _, err := dataWriteGUID(target.active); err != nil {
		return fmt.Errorf("verify active header: %w", err)
	}
	locator, err := childLocator(target.active, target.activeSize)
	if err != nil {
		return err
	}
	if err := verifyParentLocator(locator, target.config.BaseVersion, parentID); err != nil {
		return err
	}
	if target.virtual, err = loadVirtualAPI(); err != nil {
		return err
	}
	childHandle, err := target.virtual.open(file.path)
	if err != nil {
		return err
	}
	target.childHandle = childHandle
	baseHandle, err := target.virtual.open(base.path)
	if err != nil {
		return err
	}
	target.baseHandle = baseHandle
	target.logicalSize, err = target.virtual.verifyParent(childHandle, baseHandle, baseRelative, cacheName)
	return err
}

func (target *windowsTarget) verifyReadOnlyWindows() error {
	number, err := target.virtual.attachedDisk(target.childHandle)
	if err != nil {
		return err
	}
	if number != target.windows.loc.disk || number == target.esp.loc.disk || number == target.source.loc.disk {
		return errors.New("the requested Windows NTFS extent does not belong to the exact active.vhdx attachment")
	}
	handle, err := diskHandle(number)
	if err != nil {
		return err
	}
	owned := false
	defer func() {
		if !owned {
			syscall.CloseHandle(handle)
		}
	}()
	attributes, attributesErr := ioctl(handle, ioDiskAttrs, nil, 16)
	_, writableErr := ioctl(handle, ioDiskWritable, nil, 0)
	writeProtected := errors.Is(writableErr, syscall.Errno(19))
	readOnlyAttr := attributesErr == nil && len(attributes) == 16 && le.Uint64(attributes[8:])&3 == 2
	if !writeProtected || (attributesErr == nil && !readOnlyAttr) {
		return fmt.Errorf("attached logical disk is not proven write-protected: %v", writableErr)
	}
	layout, err := diskLayoutOf(handle)
	if err != nil {
		return fmt.Errorf("Windows logical disk: %w", err)
	}
	bytes, err := diskBytes(handle)
	if err != nil || bytes != target.logicalSize {
		return fmt.Errorf("logical disk size does not match the verified VHDX: %v", err)
	}
	var matched bool
	for _, part := range layout.parts {
		if part.start+part.length > bytes {
			return errors.New("offline Windows GPT exceeds the logical disk capacity")
		}
		if part.kind == basicType && part.id == target.config.WindowsPartUUID && part.start == target.windows.loc.start && part.length == target.windows.loc.length {
			if !devicePartitionMatches(target.windows, part) {
				return errors.New("Windows device number disagrees with the attached VHDX partition")
			}
			matched = true
		}
	}
	if !matched {
		return errors.New("mounted Windows volume does not match the expected GPT partition GUID and full extent of active.vhdx")
	}
	if err := target.windows.checkCleanNTFS(); err != nil {
		return err
	}
	volume := target.windows.volumeName
	if absent, err := expectAbsent(volume, `\hiberfil.sys`); err != nil || !absent {
		return fmt.Errorf("cannot prove no hibernation or Fast Startup image (hiberfil.sys must be absent): %v", err)
	}
	for _, relative := range []string{`\Windows\System32\winload.efi`, `\Windows\System32\Config\SYSTEM`} {
		file, err := checkedTree(volume, relative, false, false, syscall.GENERIC_READ, fileShare, nil)
		if err != nil {
			return fmt.Errorf("verify offline Windows installation: %w", err)
		}
		file.close()
	}
	if target.logical == nil {
		target.logical = os.NewFile(uintptr(handle), fmt.Sprintf(`\\.\PhysicalDrive%d`, number))
		target.childLayout = layout
		owned = true
	} else if layout.id != target.childLayout.id {
		return errors.New("offline Windows logical disk GUID changed")
	}
	return nil
}

func (target *windowsTarget) checkDistinctIdentities() error {
	return distinctDiskIdentities(map[uint32]diskLayout{target.esp.loc.disk: target.physicalLayout, target.windows.loc.disk: target.childLayout})
}

func distinctDiskIdentities(layouts map[uint32]diskLayout) error {
	identities := make(map[string]struct{})
	for _, layout := range layouts {
		if _, exists := identities[layout.id]; exists {
			return errors.New("duplicate disk GUID")
		}
		identities[layout.id] = struct{}{}
		for _, part := range layout.parts {
			if _, exists := identities[part.id]; exists {
				return errors.New("duplicate GPT identity on the target or attached Windows disk")
			}
			identities[part.id] = struct{}{}
		}
	}
	return physicalDisks(func(number uint32) error {
		if _, included := layouts[number]; included {
			return nil
		}
		handle, err := diskHandle(number)
		if err != nil {
			return fmt.Errorf("cannot exclude a duplicate GPT identity on disk %d: %w", number, err)
		}
		defer syscall.CloseHandle(handle)
		data, err := layoutData(handle)
		if err != nil || len(data) < 4 {
			return fmt.Errorf("cannot verify other disk %d layout: %v", number, err)
		}
		if le.Uint32(data) != 1 {
			return nil
		}
		layout, err := parseGPT(data)
		if err != nil {
			return err
		}
		if _, found := identities[layout.id]; found {
			return errors.New("another disk has a conflicting GPT identity")
		}
		for _, part := range layout.parts {
			if _, found := identities[part.id]; found {
				return errors.New("another partition has a conflicting GPT identity")
			}
		}
		return nil
	})
}

func (target *windowsTarget) recheck() error {
	for _, expected := range []mountedVolume{target.esp, target.cache, target.windows, target.source} {
		actual, err := mounted(expected.drive, expected.drive == target.source.drive)
		if err != nil || !strings.EqualFold(actual.guidRoot, expected.guidRoot) || !strings.EqualFold(actual.device, expected.device) ||
			actual.loc != expected.loc || actual.partIndex != expected.partIndex || actual.fs != expected.fs || actual.flags != expected.flags {
			return fmt.Errorf("volume mapping changed or became unreadable: %s (%v)", expected.drive, err)
		}
	}
	if err := target.inspectPhysical(); err != nil {
		return err
	}
	if err := target.checkBootSource(); err != nil {
		return err
	}
	if err := target.verifyReadOnlyWindows(); err != nil {
		return err
	}
	return target.checkDistinctIdentities()
}

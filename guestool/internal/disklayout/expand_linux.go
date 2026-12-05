package disklayout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

const expansionRegistrationMax = 1 << 20

func PreviewExpansion(ctx context.Context, request ExpandRequest) (ExpandPreview, error) {
	if err := validateExpandRequest(request); err != nil {
		return ExpandPreview{}, err
	}
	canonical, err := filepath.EvalSymlinks(request.TargetRoot)
	if err != nil || canonical != request.TargetRoot {
		return ExpandPreview{}, errors.New("target root must be an existing mount path without symlinks")
	}
	rootDir, err := os.OpenFile(request.TargetRoot, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return ExpandPreview{}, fmt.Errorf("open offline root: %w", err)
	}
	defer rootDir.Close()
	probe := linuxInspector()
	mounts, err := probe.mountTable(ctx)
	if err != nil {
		return ExpandPreview{}, err
	}
	var mountID uint64
	for _, mount := range mounts {
		if mount.Target == request.TargetRoot {
			if mountID != 0 || mount.ID == 0 || mount.Root != "/" || mount.Filesystem != "ext4" ||
				!readOnlyExpansionMount(mount.VFSOptions) || !readOnlyExpansionMount(mount.FSOptions) {
				return ExpandPreview{}, errors.New("not a unique, offline, read-only ext4 root mount")
			}
			mountID = mount.ID
		}
	}
	if actual, err := linuxFileMountID(rootDir); err != nil || mountID == 0 || actual != mountID {
		return ExpandPreview{}, errors.New("cannot pin the visible offline root mount")
	}
	root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", rootDir.Fd()))
	if err != nil {
		return ExpandPreview{}, err
	}
	defer root.Close()
	identity, err := readExpansionRegistration(root, mountID)
	if err != nil {
		return ExpandPreview{}, err
	}
	devices, err := probe.blockDevices(ctx)
	if err != nil {
		return ExpandPreview{}, err
	}
	disk, err := matchInstalledDisk(devices, identity, probe.block)
	if err != nil {
		return ExpandPreview{}, err
	}
	if !deviceName(disk.Name) || request.TargetDisk != "/dev/"+disk.Name || !deviceName(disk.Children[3].Name) {
		return ExpandPreview{}, errors.New("selected disk does not match the offline CloudOS registration")
	}
	if mounted, err := checkExpansionMounts(mounts, disk, request.TargetRoot, probe.sourceDevice); err != nil || mounted.ID != mountID {
		return ExpandPreview{}, errors.Join(errors.New("unsafe offline target mounts"), err)
	}
	sequence, err := linuxLocalDiskSequence(disk.Number)
	if err != nil {
		return ExpandPreview{}, err
	}
	whole, err := os.OpenFile(request.TargetDisk, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ExpandPreview{}, fmt.Errorf("open selected whole disk read-only: %w", err)
	}
	defer whole.Close()
	cache := disk.Children[3]
	cacheFile, err := os.OpenFile("/dev/"+cache.Name, os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ExpandPreview{}, fmt.Errorf("WINCACHE must be unmounted and available for an exclusive read-only open: %w", err)
	}
	defer cacheFile.Close()
	verifyDevices := func() error {
		if err := verifyExpansionDevice(whole, disk, disk.SectorBytes, sequence); err != nil {
			return err
		}
		return verifyExpansionDevice(cacheFile, cache, disk.SectorBytes, sequence)
	}
	if err := verifyDevices(); err != nil {
		return ExpandPreview{}, err
	}
	layout, err := readExpansionGPT(whole, disk.SizeBytes, disk.SectorBytes, identity)
	if err != nil {
		return ExpandPreview{}, err
	}
	if err := matchExpansionGeometry(disk, layout); err != nil {
		return ExpandPreview{}, err
	}
	preview, err := planExpansion(layout, request)
	if err != nil {
		return ExpandPreview{}, err
	}
	preview.VolumeSerial, preview.CurrentVolumeBytes, err = readExpansionNTFS(cacheFile, disk.SectorBytes, cache.SizeBytes)
	if err != nil {
		return ExpandPreview{}, err
	}
	currentMounts, err := probe.mountTable(ctx)
	if err != nil {
		return ExpandPreview{}, err
	}
	if mounted, err := checkExpansionMounts(currentMounts, disk, request.TargetRoot, probe.sourceDevice); err != nil || mounted.ID != mountID {
		return ExpandPreview{}, errors.Join(errors.New("target mounts changed during preview"), err)
	}
	if visible, err := linuxMountID(request.TargetRoot); err != nil || visible != mountID {
		return ExpandPreview{}, errors.New("visible target root changed during preview")
	}
	if present, err := linuxLocalDiskSequence(disk.Number); err != nil || present != sequence {
		return ExpandPreview{}, errors.New("target disk changed during preview")
	}
	if err := verifyDevices(); err != nil {
		return ExpandPreview{}, err
	}
	preview.Identity, preview.DiskSequence = identity, sequence
	return preview, ctx.Err()
}

func verifyExpansionDevice(file *os.File, device blockDevice, sectorBytes uint64, sequence string) error {
	if err := verifyPinnedDisk(file, device.Number, sequence); err != nil {
		return err
	}
	var size uint64
	var sector uint32
	if err := blockIOCTL(file, blkSize64, unsafe.Pointer(&size)); err != nil || size != device.SizeBytes {
		return errors.New("opened device size does not match the block inventory")
	}
	if err := blockIOCTL(file, blkLogicalSize, unsafe.Pointer(&sector)); err != nil || uint64(sector) != sectorBytes {
		return errors.New("opened device sector size does not match the block inventory")
	}
	return nil
}

func readExpansionRegistration(root *os.Root, mountID uint64) (Identity, error) {
	for _, directory := range []string{".", "etc", "etc/tci"} {
		if err := verifyMountDirectory(root, directory); err != nil {
			return Identity{}, err
		}
	}
	for _, conflicting := range []string{"etc/tci/factory-native.json", "etc/tci/desktop-volume.json", "etc/tci/.lan-first-install.pending"} {
		if _, err := root.Lstat(conflicting); !errors.Is(err, os.ErrNotExist) {
			return Identity{}, fmt.Errorf("unsupported registration or pending first install: %s", conflicting)
		}
	}
	file, err := root.OpenFile(registrationRelative, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Identity{}, fmt.Errorf("open offline native-vhdx registration: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Identity{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Uid != 0 || stat.Nlink != 1 {
		return Identity{}, errors.New("native-vhdx registration is not a protected regular file")
	}
	if actual, err := linuxFileMountID(file); err != nil || actual != mountID {
		return Identity{}, errors.New("native-vhdx registration is outside the offline mount")
	}
	data, err := io.ReadAll(io.LimitReader(file, expansionRegistrationMax+1))
	if err != nil || len(data) > expansionRegistrationMax {
		return Identity{}, errors.New("unreadable or oversized native-vhdx registration")
	}
	var registration struct {
		Protocol int      `json:"protocol"`
		Identity Identity `json:"identity"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&registration); err != nil || registration.Protocol != 1 || !validRegistration(nativeMounts, registration.Identity) {
		return Identity{}, errors.New("invalid native-vhdx registration protocol or GPT identity")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Identity{}, errors.New("trailing data in native-vhdx registration")
	}
	return registration.Identity, nil
}

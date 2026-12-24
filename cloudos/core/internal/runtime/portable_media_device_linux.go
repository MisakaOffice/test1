package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func ListPortableDevices(ctx context.Context) ([]ImportMediaDevice, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nodes, err := probeImportMedia(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := portableRegisteredVolumeIDs()
	if err != nil {
		return nil, err
	}
	blocked := make(map[string]bool)
	for _, disk := range nodes {
		if disk.Type == "disk" && portableProtectedDisk(disk, ids) {
			blocked[disk.MajorMinor] = true
		}
	}
	devices := make([]ImportMediaDevice, 0)
	for _, device := range eligibleImportMedia(nodes) {
		if device.diskSeq != "" && supportedPortableFilesystem(device.Filesystem) && !blocked[device.diskNumber] {
			devices = append(devices, device)
		}
	}
	return devices, ctx.Err()
}

func resolvePortableMediaDevice(ctx context.Context, id string) (ImportMediaDevice, error) {
	devices, err := ListPortableDevices(ctx)
	if err != nil {
		return ImportMediaDevice{}, err
	}
	for _, device := range devices {
		if device.ID == id {
			return device, nil
		}
	}
	return ImportMediaDevice{}, portableVolumeUnavailable(os.ErrNotExist)
}

func portableProtectedDisk(device importMediaBlockDevice, ids map[string]bool) bool {
	for _, id := range []string{device.TableUUID, device.PartUUID, device.UUID} {
		if ids[strings.ToLower(id)] {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(device.Label)) {
	case "cloudos", "wincache", "cloudosdata":
		return true
	}
	for _, mount := range append([]string{device.MountPoint}, device.Mounts...) {
		if mount == "/mnt/cloudos-wincache" || strings.HasPrefix(mount, "/mnt/cloudos-wincache/") {
			return true
		}
	}
	for _, child := range device.Children {
		if portableProtectedDisk(child, ids) {
			return true
		}
	}
	return false
}

type portableRegistrationIDs struct {
	DiskGUID       string
	ESPPartUUID    string
	CloudPartUUID  string
	CachePartUUID  string
	OSPartUUID     string
	RepositoryUUID string
}

func portableRegisteredVolumeIDs() (map[string]bool, error) {
	ids := make(map[string]bool)
	for _, name := range []string{"/etc/tci/factory-native.json", "/etc/tci/native-vhdx.json", "/etc/tci/desktop-volume.json"} {
		file, err := openLinuxImportMediaAt(linuxImportMediaAtCWD, name, linuxImportMediaReadFD|syscall.O_NOFOLLOW)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		identity, err := readPortableRegistration(file)
		if err := errors.Join(err, file.Close()); err != nil {
			return nil, fmt.Errorf("cannot safely exclude registered disks from portable media: %w", err)
		}
		for _, id := range []string{identity.DiskGUID, identity.ESPPartUUID, identity.CloudPartUUID, identity.CachePartUUID, identity.OSPartUUID, identity.RepositoryUUID} {
			if id != "" {
				ids[strings.ToLower(id)] = true
			}
		}
	}
	return ids, nil
}

func readPortableRegistration(file *os.File) (portableRegistrationIDs, error) {
	info, err := file.Stat()
	if err != nil {
		return portableRegistrationIDs{}, err
	}
	const limit = 64 << 10
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 || info.Size() > limit {
		return portableRegistrationIDs{}, errors.New("untrusted disk registration")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return portableRegistrationIDs{}, errors.Join(errors.New("unreadable disk registration"), err)
	}
	var config struct {
		portableRegistrationIDs
		Identity portableRegistrationIDs `json:"identity"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return portableRegistrationIDs{}, errors.New("invalid disk registration")
	}
	if config.Identity.DiskGUID != "" {
		return config.Identity, nil
	}
	if config.DiskGUID == "" {
		return portableRegistrationIDs{}, errors.New("registered disk has no identity")
	}
	return config.portableRegistrationIDs, nil
}

func pinLinuxPortableDevice(device ImportMediaDevice, exclusive bool) (*os.File, error) {
	file, err := pinLinuxImportMediaDevice(device)
	if err != nil {
		return nil, err
	}
	if exclusive {
		claimed, err := reopenLinuxImportMediaFD(file, device.Path, syscall.O_EXCL)
		file.Close()
		if err != nil {
			return nil, err
		}
		file = claimed
	}
	if err := verifyLinuxPortableDevice(file, device); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func verifyLinuxPortableDevice(source *os.File, device ImportMediaDevice) error {
	if err := verifyLinuxImportMediaSource(source, device); err != nil {
		return err
	}
	disk, err := filepath.EvalSymlinks("/sys/dev/block/" + device.MajorMinor)
	if err != nil {
		return err
	}
	if device.diskNumber != device.MajorMinor {
		disk = filepath.Dir(disk)
	}
	parent, err := os.ReadFile(filepath.Join(disk, "dev"))
	if err != nil || strings.TrimSpace(string(parent)) != device.diskNumber {
		return errors.Join(errors.New("selected block device parent changed"), err)
	}
	var sequence uint64
	request := uintptr(0x80081280)
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le":
		request = 0x40081280
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, source.Fd(), request, uintptr(unsafe.Pointer(&sequence)))
	if errno != 0 {
		return fmt.Errorf("read pinned disk generation: %w", errno)
	}
	if sequence == 0 || strconv.FormatUint(sequence, 10) != device.diskSeq || importMediaDiskSequence(device.diskNumber) != device.diskSeq {
		return errors.New("selected disk was unplugged or replaced")
	}
	return nil
}

func requireLinuxPortableWritable(source *os.File) error {
	var readOnly int32
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, source.Fd(), 0x125e, uintptr(unsafe.Pointer(&readOnly)))
	if errno != 0 {
		return fmt.Errorf("cannot verify block device write protection: %w", errno)
	}
	if readOnly != 0 {
		return syscall.EROFS
	}
	return nil
}

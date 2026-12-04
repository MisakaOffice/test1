package desktopvolume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	blkSize64 = 0x80081272
	blkSector = 0x1268
	blkSeq    = 0x80081280
	blkFlush  = 0x1261
	blkROGet  = 0x125e
	noFollow  = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
)

type linuxLayout struct {
	bindings
	parentPath string
	partPath   string
	sequence   uint64
	sector     uint32
	espGPT     partition
	osGPT      partition
	repository *os.File
	mountID    string
}

func inspectLayout(ctx context.Context, profile Profile) (*linuxLayout, error) {
	if err := profile.validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	vendor, err := os.ReadFile("/sys/class/dmi/id/sys_vendor")
	if err != nil || strings.TrimSpace(string(vendor)) != "VMware, Inc." {
		return nil, errors.New("desktopvolume: enrolled VMware firmware platform is required")
	}
	machine, err := os.ReadFile("/sys/class/dmi/id/product_uuid")
	if err != nil || !strings.EqualFold(strings.TrimSpace(string(machine)), profile.MachineUUID) {
		return nil, errors.New("desktopvolume: current VMware UUID does not match enrollment")
	}
	data, err := linuxOutput(ctx, "/usr/bin/lsblk", nil, "--all", "--list", "--json", "--output", "NAME,TYPE,MAJ:MIN,PTTYPE,PTUUID,PARTTYPE,PARTUUID,FSTYPE,UUID")
	if err != nil {
		return nil, fmt.Errorf("inspect registered devices: %w", err)
	}
	var inventory struct {
		Devices []blockDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		return nil, err
	}
	match, err := matchDevices(profile, inventory.Devices)
	if err != nil {
		return nil, err
	}
	parentPath, err := blockPath(match.disk.Number)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(parentPath, "partition")); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("registered GPT disk is not a whole parent device")
	}
	partPath, err := blockPath(match.system.Number)
	if err != nil || filepath.Dir(partPath) != parentPath {
		return nil, errors.New("registered C: is not on the registered GPT disk")
	}
	espPath, err := blockPath(match.esp.Number)
	if err != nil || filepath.Dir(espPath) != parentPath {
		return nil, errors.New("registered ESP is not on the registered GPT disk")
	}
	repoDevice, err := blockPath(match.repo.Number)
	if err != nil || repoDevice == parentPath || strings.HasPrefix(repoDevice, parentPath+"/") {
		return nil, errors.New("repository must be on a separate ext4 block device")
	}
	parent, err := openBlock(match.disk, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	var sequence, capacity uint64
	var sector uint32
	if err := errors.Join(ioctl(parent, blkSeq, &sequence), ioctl(parent, blkSize64, &capacity), ioctl(parent, blkSector, &sector)); err != nil || sequence == 0 || capacity > math.MaxInt64 {
		return nil, fmt.Errorf("cannot pin registered GPT disk instance and capacity: %v", err)
	}
	esp, system, err := readGPT(parent, capacity, uint64(sector), profile)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(verifyPartition(espPath, esp, sector), verifyPartition(partPath, system, sector)); err != nil {
		return nil, err
	}
	repo, mountID, err := openRepository(ctx, match.repo, profile.RepositoryUUID)
	if err != nil {
		return nil, err
	}
	return &linuxLayout{bindings: match, parentPath: parentPath, partPath: partPath, sequence: sequence,
		sector: sector, espGPT: esp, osGPT: system, repository: repo, mountID: mountID}, nil
}

func blockPath(number string) (string, error) {
	if !deviceNumber.MatchString(number) {
		return "", errors.New("invalid device number")
	}
	path, err := filepath.EvalSymlinks("/sys/dev/block/" + number)
	if err != nil || !strings.HasPrefix(path, "/sys/devices/") || strings.HasPrefix(path, "/sys/devices/virtual/") {
		return "", fmt.Errorf("block %s is not a direct kernel device", number)
	}
	return path, nil
}

func sysfsNumber(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
}

func verifyPartition(path string, expected partition, sector uint32) error {
	number, errNumber := sysfsNumber(filepath.Join(path, "partition"))
	start, errStart := sysfsNumber(filepath.Join(path, "start"))
	size, errSize := sysfsNumber(filepath.Join(path, "size"))
	units := uint64(sector) / 512
	if errors.Join(errNumber, errStart, errSize) != nil || number != uint64(expected.Number) || start != expected.Start*units || size != expected.Sectors*units {
		return errors.New("kernel partition geometry does not match the registered on-disk GPT")
	}
	return nil
}

func openBlock(device blockDevice, mode int) (*os.File, error) {
	if !identifier.MatchString(device.Name) || !deviceNumber.MatchString(device.Number) {
		return nil, errors.New("invalid block device name or number")
	}
	file, err := os.OpenFile("/dev/"+device.Name, mode|noFollow, 0)
	if err != nil {
		return nil, err
	}
	var stat syscall.Stat_t
	if err = syscall.Fstat(int(file.Fd()), &stat); err != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxNumber(uint64(stat.Rdev)) != device.Number {
		file.Close()
		return nil, errors.New("opened descriptor does not match the registered block device")
	}
	return file, nil
}

func ioctl[Value uint32 | uint64](file *os.File, request uintptr, value *Value) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), request, uintptr(unsafe.Pointer(value)))
	if errno != 0 {
		return errno
	}
	return nil
}

func linuxNumber(number uint64) string {
	return fmt.Sprintf("%d:%d", (number>>8)&0xfff|(number>>32)&0xfffff000, number&0xff|(number>>12)&0xffffff00)
}

func deviceOf(path string) (string, error) {
	var stat syscall.Stat_t
	if !filepath.IsAbs(path) {
		return "", errors.New("non-absolute kernel source path")
	}
	if err := syscall.Stat(path, &stat); err != nil {
		return "", err
	}
	switch stat.Mode & syscall.S_IFMT {
	case syscall.S_IFBLK:
		return linuxNumber(uint64(stat.Rdev)), nil
	case syscall.S_IFREG:
		return linuxNumber(uint64(stat.Dev)), nil
	default:
		return "", errors.New("unsupported kernel source type")
	}
}

func (layout *linuxLayout) offline() error {
	for _, path := range []string{layout.parentPath, layout.partPath} {
		holders, err := os.ReadDir(filepath.Join(path, "holders"))
		if err != nil || len(holders) != 0 {
			return errors.New("C: or its parent disk has active or unverifiable holders")
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	swaps, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return err
	}
	return verifyOffline(string(mounts), string(swaps), map[string]bool{layout.disk.Number: true, layout.system.Number: true}, false, deviceOf)
}

func (layout *linuxLayout) pin(writable bool) (*os.File, error) {
	if err := layout.offline(); err != nil {
		return nil, err
	}
	mode := os.O_RDONLY
	if writable {
		mode = os.O_RDWR
	}
	file, err := openBlock(layout.system, mode|syscall.O_EXCL)
	if err != nil {
		return nil, fmt.Errorf("C: cannot be opened exclusively: %w", err)
	}
	if err = errors.Join(layout.verifyPin(file), layout.offline()); err != nil {
		file.Close()
		return nil, err
	}
	if writable {
		var readOnly uint32
		if err := ioctl(file, blkROGet, &readOnly); err != nil || readOnly != 0 {
			file.Close()
			return nil, errors.New("registered C: is read-only or write access cannot be verified")
		}
	}
	return file, nil
}

func (layout *linuxLayout) verifyPin(file *os.File) error {
	var capacity, sequence uint64
	var sector uint32
	if err := errors.Join(ioctl(file, blkSize64, &capacity), ioctl(file, blkSeq, &sequence), ioctl(file, blkSector, &sector)); err != nil ||
		sequence != layout.sequence || sector != layout.sector || capacity != layout.osGPT.Sectors*uint64(layout.sector) {
		return errors.New("pinned C: disk instance or geometry changed")
	}
	path, err := blockPath(layout.system.Number)
	if err != nil || path != layout.partPath {
		return errors.New("pinned C: no longer matches the kernel partition")
	}
	return verifyPartition(path, layout.osGPT, layout.sector)
}

func fileMountID(file *os.File) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", file.Fd()))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			id = strings.TrimSpace(id)
			if _, err = strconv.ParseUint(id, 10, 64); err != nil {
				return "", err
			}
			return id, nil
		}
	}
	return "", errors.New("kernel mount ID unavailable")
}

func openRepository(ctx context.Context, device blockDevice, uuid string) (*os.File, string, error) {
	path, err := filepath.EvalSymlinks(repoPath)
	if err != nil || path != repoPath {
		return nil, "", errors.New("registered repository path is missing or traverses symlinks")
	}
	file, err := os.OpenFile(repoPath, os.O_RDONLY|noFollow|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, "", err
	}
	id, err := verifyRepository(ctx, file, device, uuid)
	if err != nil {
		file.Close()
		return nil, "", err
	}
	return file, id, nil
}

func verifyRepository(ctx context.Context, file *os.File, device blockDevice, uuid string) (string, error) {
	var stat syscall.Stat_t
	var fs syscall.Statfs_t
	if err := errors.Join(syscall.Fstat(int(file.Fd()), &stat), syscall.Fstatfs(int(file.Fd()), &fs)); err != nil || stat.Uid != 0 || stat.Mode&0022 != 0 || linuxNumber(uint64(stat.Dev)) != device.Number || fs.Type != 0xef53 {
		return "", errors.New("repository is not the registered protected ext4 filesystem")
	}
	id, err := fileMountID(file)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	mounts, err := mountEntries(string(data))
	if err != nil {
		return "", err
	}
	matched := false
	for _, mount := range mounts {
		if mount.id == id && mount.number == device.Number && mount.target == repoPath && mount.root == "/" && mount.fs == "ext4" && strings.Contains(","+mount.options+",", ",rw,") {
			matched = true
		}
	}
	if !matched {
		return "", errors.New("registered ext4 volume is not mounted at /tci/systems")
	}
	block, err := openBlock(device, os.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer block.Close()
	info, err := linuxOutput(ctx, "/usr/sbin/blkid", block, "-p", "-D", "-o", "export", "/proc/self/fd/3")
	if err != nil {
		return "", err
	}
	values := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(info)), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok || values[name] != "" {
			return "", errors.New("ambiguous repository filesystem probe")
		}
		values[name] = value
	}
	if values["TYPE"] != "ext4" || !strings.EqualFold(values["UUID"], uuid) || values["PTTYPE"] != "" {
		return "", errors.New("repository filesystem UUID or type does not match enrollment")
	}
	return id, nil
}

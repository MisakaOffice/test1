package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const mountInfoPath = "/proc/thread-self/mountinfo"

var (
	deviceName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)
	loopName   = regexp.MustCompile(`^loop[0-9]+$`)
	nbdName    = regexp.MustCompile(`^nbd[0-9]+$`)
)

func readMounts(path string) ([]mountEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return parseMountInfo(file)
}

func checkMachine(registered profile) error {
	value, err := readText("/sys/class/dmi/id/product_uuid")
	if err != nil || !strings.EqualFold(value, registered.machine.String()) {
		return fmt.Errorf("DMI product UUID does not identify the enrolled factory machine: %v", err)
	}
	return nil
}

func sysNumber(path string) (uint64, error) {
	value, err := readText(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(value, 10, 64)
}

func linuxDevice(dev uint64) string {
	major := (dev>>8)&0xfff | (dev>>32)&0xfffff000
	minor := dev&0xff | (dev>>12)&0xffffff00
	return fmt.Sprintf("%d:%d", major, minor)
}

func deviceStat(info os.FileInfo) (*syscall.Stat_t, bool) {
	if info == nil {
		return nil, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return stat, ok && stat.Mode&syscall.S_IFMT == syscall.S_IFBLK
}

func openBlock(path, dev string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|flags, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	stat, ok := deviceStat(info)
	if err != nil || !ok || linuxDevice(uint64(stat.Rdev)) != dev {
		return nil, errors.Join(fmt.Errorf("%s is not kernel block device %s: %v", path, dev, err), file.Close())
	}
	return file, nil
}

func findDisk(ctx context.Context, registered profile) (diskTarget, error) {
	return findDiskMode(ctx, registered, false)
}

func findDiskMode(ctx context.Context, registered profile, provision bool) (diskTarget, error) {
	mounts, err := readMounts(mountInfoPath)
	if err != nil {
		return diskTarget{}, err
	}
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return diskTarget{}, err
	}
	var result diskTarget
	var physical string
	for _, entry := range entries {
		name := entry.Name()
		if !deviceName.MatchString(name) {
			return result, fmt.Errorf("unsupported block device name %q", name)
		}
		sys, err := filepath.EvalSymlinks(filepath.Join("/sys/block", name))
		if err != nil {
			return result, err
		}
		sectors, err := sysNumber(sys + "/size")
		if err != nil {
			return result, err
		}
		if strings.HasPrefix(sys, "/sys/devices/virtual/block/") {
			if sectors == 0 && (loopName.MatchString(name) || nbdName.MatchString(name)) {
				continue
			}
			if loopName.MatchString(name) {
				dev, devErr := readText(sys + "/dev")
				backing, backingErr := readText(sys + "/loop/backing_file")
				ro, roErr := readText(sys + "/ro")
				if devErr == nil && backingErr == nil && roErr == nil && ro == "1" && validLiveLoop(mounts, dev, backing) {
					continue
				}
			}
			return result, fmt.Errorf("unexpected active virtual block device %s", name)
		}
		if !strings.HasPrefix(sys, "/sys/devices/") {
			return result, fmt.Errorf("unrecognized sysfs topology for %s", name)
		}
		if kind, err := readText(sys + "/device/type"); err == nil && kind == "5" && strings.HasPrefix(name, "sr") {
			continue
		}
		removable, removableErr := readText(sys + "/removable")
		ro, roErr := readText(sys + "/ro")
		if physical != "" || sectors == 0 || removableErr != nil || removable != "0" || roErr != nil || ro != "0" {
			return result, fmt.Errorf("expected a single fixed writable physical disk; refused %s", name)
		}
		physical = sys
	}
	if physical == "" {
		return result, errors.New("no single physical factory disk was found")
	}
	result.path = "/dev/" + filepath.Base(physical)
	dev, err := readText(physical + "/dev")
	if err != nil {
		return result, err
	}
	sectors, err := sysNumber(physical + "/size")
	if err != nil || sectors == 0 || sectors > (1<<63-1)/512 {
		return result, fmt.Errorf("invalid physical disk capacity: %v", err)
	}
	result.sector, err = sysNumber(physical + "/queue/logical_block_size")
	if err != nil {
		return result, err
	}
	file, err := openBlock(result.path, dev, 0)
	if err != nil {
		return result, err
	}
	result.table, err = readGPT(file, sectors*512, result.sector)
	if err := errors.Join(err, file.Close()); err != nil {
		return result, fmt.Errorf("on-disk GPT: %w", err)
	}
	if provision {
		if err := validatePartitionTypes(result.table, espType, msrType, linuxType, basicType); err != nil {
			return result, err
		}
		if registered.disk != result.table.id {
			return result, errors.New("confirmed GUID does not identify the running CloudOS disk")
		}
	} else if err := validateOuter(registered, result.table); err != nil {
		return result, err
	}
	if err := findKernelParts(&result, physical); err != nil {
		return result, err
	}
	installed, err := verifyCloudRoot(mounts, result.parts[2])
	if err != nil {
		return result, err
	}
	result.installed = installed
	for _, filesystem := range []struct{ path, kind, label string }{
		{result.parts[2].path, "ext4", "CLOUDOS"}, {result.parts[3].path, "ntfs", cacheLabel},
	} {
		if err := probeFS(ctx, filesystem.path, filesystem.kind, filesystem.label); err != nil {
			return result, err
		}
	}
	return result, nil
}

func findKernelParts(disk *diskTarget, physical string) error {
	children, err := os.ReadDir(physical)
	if err != nil {
		return err
	}
	for _, child := range children {
		if !child.IsDir() || !deviceName.MatchString(child.Name()) {
			continue
		}
		sys := filepath.Join(physical, child.Name())
		number, err := sysNumber(sys + "/partition")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || number == 0 || number > uint64(len(disk.parts)) || disk.parts[number-1].path != "" {
			return fmt.Errorf("unexpected Linux kernel partition %s: %v", child.Name(), err)
		}
		geometry := disk.table.parts[number-1]
		start, startErr := sysNumber(sys + "/start")
		size, sizeErr := sysNumber(sys + "/size")
		dev, devErr := readText(sys + "/dev")
		if startErr != nil || sizeErr != nil || devErr != nil || start != geometry.first*disk.sector/512 || size != geometry.count*disk.sector/512 {
			return fmt.Errorf("kernel partition geometry disagrees with GPT P%d", number)
		}
		path := "/dev/" + child.Name()
		file, err := openBlock(path, dev, 0)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		disk.parts[number-1] = blockPartition{path, dev, sys}
	}
	for _, part := range disk.parts {
		if part.path == "" {
			return errors.New("not all enrolled GPT partitions are present in the Linux kernel")
		}
	}
	return nil
}

func verifyCloudRoot(mounts []mountEntry, cloud blockPartition) (bool, error) {
	var overlay, live bool
	for _, entry := range mounts {
		if entry.target == "/" && entry.root == "/" {
			if entry.kind == "ext4" && entry.dev == cloud.dev {
				return true, nil
			}
			overlay = entry.kind == "overlay" || overlay
		}
		live = live || (entry.kind == "squashfs" && entry.root == "/" && entry.hasOptions("ro") && liveDirectory(entry.target))
	}
	if !overlay || !live {
		return false, errors.New("CloudOS is not running from enrolled P3 or a recognized live SquashFS/overlay")
	}
	return false, nil
}

func mountedPartition(mounts []mountEntry, part blockPartition) bool {
	for _, entry := range mounts {
		if entry.dev == part.dev || entry.source == part.path {
			return true
		}
		if strings.HasPrefix(entry.source, "/dev/") && (entry.kind == "fuseblk" || strings.HasPrefix(entry.kind, "fuse.ntfs")) {
			if info, err := os.Stat(entry.source); err == nil {
				if stat, ok := deviceStat(info); ok && linuxDevice(uint64(stat.Rdev)) == part.dev {
					return true
				}
			}
		}
	}
	return false
}

func cacheBusy(part blockPartition) (bool, error) {
	for _, path := range []string{mountInfoPath, "/proc/1/mountinfo"} {
		mounts, err := readMounts(path)
		if err != nil {
			return false, err
		}
		if mountedPartition(mounts, part) {
			return true, nil
		}
	}
	entries, err := os.ReadDir(part.sys + "/holders")
	if err != nil || len(entries) > 0 {
		return len(entries) > 0, err
	}
	swaps, err := readText("/proc/swaps")
	if err != nil || !strings.HasPrefix(swaps, "Filename") || strings.Contains(swaps, "\n") {
		return true, err
	}
	file, err := openBlock(part.path, part.dev, syscall.O_EXCL)
	if errors.Is(err, syscall.EBUSY) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, file.Close()
}

func requireIdleCache(part blockPartition) error {
	busy, err := cacheBusy(part)
	if err != nil {
		return err
	}
	if busy {
		return errors.New("WINCACHE is mounted, held or active swap is present; stop without mounting it")
	}
	return nil
}

func sameDisk(left, right diskTarget) bool {
	if left.path != right.path || left.sector != right.sector || left.parts != right.parts || left.table.id != right.table.id ||
		len(left.table.parts) != len(right.table.parts) || left.installed != right.installed {
		return false
	}
	for index, part := range left.table.parts {
		if part != right.table.parts[index] {
			return false
		}
	}
	return true
}

func readDiskID(profileUUID vhdx.GUID, actual string) bool {
	return strings.EqualFold(profileUUID.String(), actual)
}

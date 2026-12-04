package disklayout

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func PreviewInstall(ctx context.Context, request InstallRequest) (InstallPreview, error) {
	target, err := inspectInstallTarget(ctx, request)
	return target.InstallPreview, err
}

func InstallEmptyDisk(ctx context.Context, request InstallRequest) (Identity, error) {
	return runInstall(ctx, request, os.Geteuid(), inspectInstallTarget, applyLinuxInstall)
}

func inspectInstallTarget(ctx context.Context, request InstallRequest) (installTarget, error) {
	if os.Geteuid() != 0 || runtime.GOARCH != "amd64" {
		return installTarget{}, errors.New("installer requires root on Linux amd64")
	}
	if err := validateInstallPaths(request); err != nil {
		return installTarget{}, err
	}
	if err := checkInstallTools(); err != nil {
		return installTarget{}, err
	}
	probe := linuxInspector()
	devices, err := probe.blockDevices(ctx)
	if err != nil {
		return installTarget{}, err
	}
	mounts, err := probe.mountTable(ctx)
	if err != nil {
		return installTarget{}, err
	}
	canonical, err := filepath.EvalSymlinks(request.TargetDisk)
	if err != nil {
		return installTarget{}, err
	}
	if canonical != request.TargetDisk {
		return installTarget{}, errors.New("target must be a canonical /dev block device path, not an alias")
	}
	number, err := linuxSourceDevice(canonical)
	if err != nil {
		return installTarget{}, err
	}
	var candidate *blockDevice
	for index := range devices {
		if devices[index].Number == number {
			if candidate != nil {
				return installTarget{}, errors.New("ambiguous target block device")
			}
			candidate = &devices[index]
		}
	}
	if candidate == nil {
		return installTarget{}, errors.New("target is not a whole disk")
	}
	sourceDisks, sourceMountID, err := inspectInstallSource(request.SourceRoot, mounts, devices)
	if err != nil {
		return installTarget{}, err
	}
	if err := verifyEmptyCandidate(*candidate, mounts, sourceDisks); err != nil {
		return installTarget{}, err
	}
	seq, err := linuxLocalDiskSequence(number)
	if err != nil {
		return installTarget{}, err
	}
	plan, err := PreviewWithSectorSize(candidate.SizeBytes, request.CloudGiB, candidate.SectorBytes)
	if err != nil {
		return installTarget{}, err
	}
	if candidate.SizeBytes > math.MaxInt64 {
		return installTarget{}, errors.New("disk size exceeds installer offset range")
	}
	root, err := os.OpenRoot(request.SourceRoot)
	if err != nil {
		return installTarget{}, err
	}
	defer root.Close()
	source, err := root.Open(".")
	if err != nil {
		return installTarget{}, err
	}
	defer source.Close()
	if visible, err := linuxFileMountID(source); err != nil || visible != sourceMountID {
		return installTarget{}, errors.New("installation source changed during preflight")
	}
	if err := checkSourceTree(root); err != nil {
		return installTarget{}, err
	}
	boot, err := loadDebianBoot(root)
	if err != nil {
		return installTarget{}, err
	}
	if err := verifyDebianBootSource(ctx, root, source, boot); err != nil {
		return installTarget{}, err
	}
	target := installTarget{
		InstallPreview: InstallPreview{
			TargetDisk: canonical, SourceRoot: request.SourceRoot, LogicalSectorBytes: candidate.SectorBytes,
			KernelVersion: boot.version, CloudLoader: BootLoaderPath, Plan: plan,
		},
		number:          number,
		sourceDisks:     sourceDisks,
		diskSeq:         seq,
		sourceMountID:   sourceMountID,
		bootFingerprint: boot.fingerprint(),
	}
	target.setConfirmation()
	return target, ctx.Err()
}

func inspectInstallSource(source string, mounts []mountEntry, devices []blockDevice) (string, uint64, error) {
	exact, err := exactInstallSourceMount(source, mounts)
	if err != nil {
		return "", 0, err
	}
	visible, err := linuxMountID(source)
	if err != nil || visible != exact.ID {
		return "", 0, errors.New("cannot verify the visible installation source mount")
	}
	disk, err := installSourceDisk(exact, mounts, devices)
	if err != nil {
		return "", 0, err
	}
	excluded := []string{disk}
	for _, entry := range mounts {
		if entry.Target == "/" || entry.Target == "/run/live/medium" {
			if backing, err := diskForSourceNumber(devices, entry.Number); err == nil && !slices.Contains(excluded, backing) {
				excluded = append(excluded, backing)
			}
		}
	}
	slices.Sort(excluded)
	return strings.Join(excluded, ","), exact.ID, nil
}

func exactInstallSourceMount(source string, mounts []mountEntry) (mountEntry, error) {
	var exact mountEntry
	for _, entry := range mounts {
		if entry.Target == source {
			if exact.Target != "" {
				return mountEntry{}, errors.New("ambiguous installation source mount")
			}
			exact = entry
		} else if strings.HasPrefix(entry.Target, source+"/") {
			return mountEntry{}, errors.New("installation source contains a nested mount")
		}
	}
	if exact.Root != "/" || exact.ID == 0 || !readOnlyMount(exact.VFSOptions) {
		return mountEntry{}, errors.New("installation source must be an exact, read-only mount of a complete CloudOS root filesystem")
	}
	return exact, nil
}

func installSourceDisk(source mountEntry, mounts []mountEntry, devices []blockDevice) (string, error) {
	switch source.Filesystem {
	case "ext4", "squashfs":
	default:
		return "", fmt.Errorf("unsupported installation source filesystem %q", source.Filesystem)
	}
	if disk, err := verifiedSourceDisk(devices, source.Number); err == nil {
		return disk, nil
	}
	if source.Filesystem != "squashfs" || !deviceNumberPattern.MatchString(source.Number) {
		return "", errors.New("cannot resolve the physical installation source disk")
	}
	loop := "/sys/dev/block/" + source.Number
	data, err := os.ReadFile(loop + "/loop/backing_file")
	if err != nil {
		return "", fmt.Errorf("resolve installation squashfs backing file: %w", err)
	}
	backing := strings.TrimSuffix(string(data), "\n")
	if !cleanAbsolutePath(backing) {
		return "", errors.New("invalid squashfs backing file path")
	}
	file, err := os.Lstat(backing)
	if err != nil || !file.Mode().IsRegular() {
		return "", errors.New("squashfs backing file is not a visible regular file")
	}
	const pathOnly = 0x200000
	handle, err := os.OpenFile(backing, pathOnly|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer handle.Close()
	opened, err := handle.Stat()
	if err != nil || !os.SameFile(file, opened) {
		return "", errors.New("squashfs backing path changed")
	}
	inode, device, mountID, err := loopBackingIdentity(loop, source.Number, handle)
	if err != nil {
		return "", err
	}
	stat := opened.Sys().(*syscall.Stat_t)
	if inode != stat.Ino || device != linuxDeviceNumber(uint64(stat.Dev)) {
		return "", errors.New("squashfs loop backing file does not match the kernel device and inode")
	}
	for _, entry := range mounts {
		if entry.ID == mountID && entry.Number == device {
			return verifiedSourceDisk(devices, entry.Number)
		}
	}
	return "", errors.New("cannot resolve the mounted media underlying the squashfs source")
}

func verifiedSourceDisk(devices []blockDevice, number string) (string, error) {
	disk, err := diskForSourceNumber(devices, number)
	if err != nil {
		return "", err
	}
	parent, err := linuxBlockLocation(disk, false)
	if err != nil || !localSysfsPath(parent.path) {
		return "", errors.New("installation source backing is not a physical whole disk")
	}
	if number != disk {
		part, err := linuxBlockLocation(number, true)
		if err != nil || filepath.Dir(part.path) != parent.path {
			return "", errors.New("installation source partition does not belong to its reported disk")
		}
	}
	return disk, nil
}

func loopBackingIdentity(loop, number string, backing *os.File) (uint64, string, uint64, error) {
	devicePath, err := filepath.EvalSymlinks(loop)
	if err != nil {
		return 0, "", 0, err
	}
	node, err := os.OpenFile("/dev/"+filepath.Base(devicePath), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, "", 0, err
	}
	defer node.Close()
	var state syscall.Stat_t
	if err := syscall.Fstat(int(node.Fd()), &state); err != nil || state.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxDeviceNumber(uint64(state.Rdev)) != number {
		return 0, "", 0, errors.New("squashfs loop node does not match the mounted device")
	}
	var status [232]byte
	const loopGetStatus64 = 0x4c05
	if err := blockIOCTL(node, loopGetStatus64, unsafe.Pointer(&status[0])); err != nil {
		return 0, "", 0, err
	}
	mountID, err := linuxFileMountID(backing)
	return binary.LittleEndian.Uint64(status[8:]), linuxDeviceNumber(binary.LittleEndian.Uint64(status[:])), mountID, err
}

func diskForSourceNumber(devices []blockDevice, number string) (string, error) {
	if !deviceNumberPattern.MatchString(number) {
		return "", errors.New("unknown source device number")
	}
	var disk string
	for _, node := range devices {
		if node.Type != "disk" && node.Type != "rom" {
			continue
		}
		direct := node.Number == number || slices.ContainsFunc(node.Children, func(part blockDevice) bool {
			return part.Type == "part" && part.Number == number
		})
		if direct {
			if disk != "" || !deviceNumberPattern.MatchString(node.Number) {
				return "", errors.New("ambiguous physical source disk")
			}
			disk = node.Number
		}
	}
	if disk == "" {
		return "", errors.New("unsupported source device ancestry")
	}
	return disk, nil
}

func readOnlyMount(options string) bool {
	list := strings.Split(options, ",")
	return slices.Contains(list, "ro") && !slices.Contains(list, "rw")
}

func checkSourceTree(root *os.Root) error {
	if err := verifyInstallDirectories(root); err != nil {
		return fmt.Errorf("unsafe installation source: %w", err)
	}
	for _, executable := range []string{"usr/lib/systemd/systemd", "usr/local/libexec/cloudos-runtime", "usr/local/libexec/cloudos-agent"} {
		info, err := root.Stat(executable)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("installation source is missing executable %s", executable)
		}
	}
	for _, forbidden := range []string{registrationRelative, registryRelative} {
		if _, err := root.Lstat(forbidden); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("installation requires a clean source without %s", forbidden)
		}
	}
	return nil
}

func verifyInstallDirectories(root *os.Root) error {
	for _, directory := range []string{".", "boot", "etc", "etc/tci", "var", "mnt"} {
		if err := verifyMountDirectory(root, directory); err != nil {
			return err
		}
	}
	return nil
}

func linuxLocalDiskSequence(number string) (string, error) {
	location, err := linuxBlockLocation(number, false)
	if err != nil || !localSysfsPath(location.path) {
		return "", errors.New("target is not a kernel-confirmed physical whole disk")
	}
	for attribute, expected := range map[string]string{"dev": number, "removable": "0", "ro": "0"} {
		value, err := os.ReadFile(filepath.Join(location.path, attribute))
		if err != nil || strings.TrimSpace(string(value)) != expected {
			return "", fmt.Errorf("unexpected target sysfs %s", attribute)
		}
	}
	data, err := os.ReadFile(filepath.Join(location.path, "diskseq"))
	if err != nil {
		return "", err
	}
	sequence, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || sequence == 0 {
		return "", errors.New("unknown target disk sequence")
	}
	return strconv.FormatUint(sequence, 10), nil
}

func blockIOCTL(file *os.File, request uintptr, data unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), request, uintptr(data))
	runtime.KeepAlive(file)
	if errno != 0 {
		return errno
	}
	return nil
}

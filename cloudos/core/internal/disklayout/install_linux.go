package disklayout

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	if request.EraseExisting || request.RegisterUEFI {
		return Identity{}, errors.New("use the explicit selected-disk installer for erase or firmware registration")
	}
	return runInstall(ctx, request, os.Geteuid(), inspectInstallTarget, applyLinuxInstall)
}

func InstallSelectedDisk(ctx context.Context, request InstallRequest) (InstallResult, error) {
	result := InstallResult{Layout: "installed", CloudLoader: BootLoaderPath, BootRegistration: "unconfigured"}
	identity, err := runInstall(ctx, request, os.Geteuid(), inspectInstallTarget, func(ctx context.Context, target installTarget) (Identity, error) {
		identity, err := applyLinuxInstall(ctx, target)
		if err == nil && target.UEFIReady {
			result.BootRegistration = "registered"
			result.CloudBoot = fmt.Sprintf("%04X", target.firmwareSlot)
		}
		return identity, err
	})
	if err != nil {
		return InstallResult{}, err
	}
	result.Identity = identity
	return result, nil
}

func CheckInstallSource(ctx context.Context, path string) (string, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	source, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer source.Close()
	boot, err := inspectInstallTree(ctx, root, source)
	return boot.version, err
}

func inspectInstallTree(ctx context.Context, root *os.Root, source *os.File) (debianBoot, error) {
	if err := checkSourceTree(root); err != nil {
		return debianBoot{}, err
	}
	boot, err := loadDebianBoot(root)
	if err != nil {
		return debianBoot{}, err
	}
	return boot, verifyDebianBootSource(ctx, root, source, boot)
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
	seq, err := linuxLocalDiskSequence(number)
	if err != nil {
		return installTarget{}, err
	}
	plan, err := PreviewWithTail(candidate.SizeBytes, request.CloudGiB, candidate.SectorBytes, request.ReserveTailGiB)
	if err != nil {
		return installTarget{}, err
	}
	if candidate.SizeBytes > math.MaxInt64 {
		return installTarget{}, errors.New("disk size exceeds installer offset range")
	}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || !validGUID(strings.TrimSpace(string(bootID))) {
		return installTarget{}, errors.New("cannot identify this kernel boot for confirmation")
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
	boot, err := inspectInstallTree(ctx, root, source)
	if err != nil {
		return installTarget{}, err
	}
	target := installTarget{
		InstallPreview: InstallPreview{
			TargetDisk: canonical, SourceRoot: request.SourceRoot, LogicalSectorBytes: candidate.SectorBytes,
			KernelVersion: boot.version, CloudLoader: BootLoaderPath, Plan: plan, EraseExisting: request.EraseExisting,
			ExistingPartitions: []InstallPartition{}, PartitionTable: candidate.TableType, UEFIReady: request.RegisterUEFI,
		},
		number:          number,
		sourceDisks:     sourceDisks,
		diskSeq:         seq,
		sourceMountID:   sourceMountID,
		bootFingerprint: boot.fingerprint(),
		bootID:          strings.TrimSpace(string(bootID)),
	}
	if request.EraseExisting {
		if err := verifyEraseCandidate(*candidate, mounts, sourceDisks); err != nil {
			return installTarget{}, err
		}
		disk, err := os.OpenFile(canonical, os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return installTarget{}, fmt.Errorf("inspect offline erase target: %w", err)
		}
		defer disk.Close()
		fingerprint, parts, err := inspectErasure(ctx, disk, target, *candidate)
		if err != nil {
			return installTarget{}, err
		}
		target.partitionFingerprint, target.ExistingPartitions = fingerprint, parts
	} else if err := verifyEmptyCandidate(*candidate, mounts, sourceDisks); err != nil {
		return installTarget{}, err
	}
	if request.RegisterUEFI {
		state, err := inspectInstallFirmware()
		if err != nil {
			return installTarget{}, err
		}
		target.firmwareSlot, err = state.freeSlot()
		if err != nil {
			return installTarget{}, err
		}
		target.firmwareFingerprint = state.fingerprint()
	}
	target.setConfirmation()
	return target, ctx.Err()
}

func inspectErasure(ctx context.Context, disk *os.File, target installTarget, candidate blockDevice) (string, []InstallPartition, error) {
	if err := verifyOpenTarget(disk, target); err != nil {
		return "", nil, err
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	sector := target.LogicalSectorBytes
	table, err := inspectEraseGPT(disk, target.Plan.TotalBytes, sector)
	if err != nil {
		return "", nil, err
	}
	var guid [16]byte
	putGPTGUID(guid[:], candidate.TableGUID)
	if guid != table.guid || len(candidate.Children) != len(table.partitions) {
		return "", nil, errors.New("target GPT and kernel partition inventory disagree")
	}
	parent, err := linuxBlockLocation(target.number, false)
	if err != nil {
		return "", nil, err
	}
	parts := make([]InstallPartition, len(table.partitions))
	for _, child := range candidate.Children {
		location, err := linuxBlockLocation(child.Number, true)
		if err != nil || filepath.Dir(location.path) != parent.path || filepath.Base(location.path) != child.Name {
			return "", nil, errors.New("target partition sysfs ancestry is inconsistent")
		}
		index := slices.IndexFunc(table.partitions, func(part eraseGPTPart) bool { return part.number == location.partition })
		if index < 0 || parts[index].Device != "" {
			return "", nil, errors.New("unexpected target partition number")
		}
		part := table.partitions[index]
		putGPTGUID(guid[:], child.PartGUID)
		if guid != part.guid || child.Start512*512 != part.first*sector || child.SizeBytes != (part.last-part.first+1)*sector {
			return "", nil, errors.New("target partition geometry or GUID changed")
		}
		parts[index] = InstallPartition{"/dev/" + child.Name, strings.ToLower(child.PartGUID), child.Filesystem, part.first * sector, child.SizeBytes}
	}
	return table.fingerprint, parts, nil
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
	for _, entry := range mounts {
		if livePath(entry.Target) != fetchMedium || entry.Filesystem != "ramfs" {
			continue
		}
		cmdline, err := os.ReadFile("/proc/cmdline")
		if err != nil {
			return "", 0, err
		}
		medium, ok := fetchSource(string(cmdline), mounts)
		if !ok || source != fetchRoot {
			return "", 0, errors.New("cannot verify Debian Live fetch mount chain")
		}
		file, err := inspectLoopFile(exact)
		if err != nil {
			return "", 0, err
		}
		identity := file.ramIdentity(medium)
		if identity == "" {
			return "", 0, errors.New("installation loop is not backed by the verified Live RAM file")
		}
		return identity, exact.ID, nil
	}
	disk, err := installSourceDisk(exact, mounts, devices)
	if err != nil {
		return "", 0, err
	}
	excluded := []string{disk}
	rootOverlay, liveMedium := false, false
	for _, entry := range mounts {
		isMedium := livePath(entry.Target) == fetchMedium
		if entry.Target != "/" && !isMedium {
			continue
		}
		if entry.Target == "/" && entry.Filesystem == "overlay" {
			rootOverlay = true
			continue
		}
		backing, err := verifiedSourceDisk(devices, entry.Number)
		if err != nil {
			return "", 0, fmt.Errorf("cannot resolve physical backing for %s: %w", entry.Target, err)
		}
		liveMedium = liveMedium || isMedium
		if !slices.Contains(excluded, backing) {
			excluded = append(excluded, backing)
		}
	}
	if rootOverlay && !liveMedium {
		return "", 0, errors.New("cannot verify the physical Live medium for the running overlay")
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
	if exact.Root != "/" || exact.ID == 0 || !readOnlyMount(exact.VFSOptions) || !readOnlyMount(exact.FSOptions) {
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
	file, err := inspectLoopFile(source)
	if err != nil {
		return "", err
	}
	for _, entry := range mounts {
		if entry.ID == file.mountID && entry.Number == file.device {
			return verifiedSourceDisk(devices, entry.Number)
		}
	}
	return "", errors.New("cannot resolve the mounted media underlying the squashfs source")
}

func inspectLoopFile(source mountEntry) (loopFile, error) {
	loop := "/sys/dev/block/" + source.Number
	data, err := os.ReadFile(loop + "/loop/backing_file")
	if err != nil {
		return loopFile{}, fmt.Errorf("resolve installation squashfs backing file: %w", err)
	}
	backing := strings.TrimSuffix(string(data), "\n")
	if !cleanAbsolutePath(backing) {
		return loopFile{}, errors.New("invalid squashfs backing file path")
	}
	file, err := os.Lstat(backing)
	if err != nil || !file.Mode().IsRegular() {
		return loopFile{}, errors.New("squashfs backing file is not a visible regular file")
	}
	const pathOnly = 0x200000
	handle, err := os.OpenFile(backing, pathOnly|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return loopFile{}, err
	}
	defer handle.Close()
	opened, err := handle.Stat()
	if err != nil || !os.SameFile(file, opened) {
		return loopFile{}, errors.New("squashfs backing path changed")
	}
	identity, err := loopBackingIdentity(loop, source.Number, handle)
	if err != nil {
		return loopFile{}, err
	}
	stat := opened.Sys().(*syscall.Stat_t)
	if identity.inode != stat.Ino || identity.device != linuxDeviceNumber(uint64(stat.Dev)) {
		return loopFile{}, errors.New("squashfs loop backing file does not match the kernel device and inode")
	}
	identity.path = backing
	return identity, nil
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

func loopBackingIdentity(loop, number string, backing *os.File) (loopFile, error) {
	devicePath, err := filepath.EvalSymlinks(loop)
	if err != nil {
		return loopFile{}, err
	}
	node, err := os.OpenFile("/dev/"+filepath.Base(devicePath), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return loopFile{}, err
	}
	defer node.Close()
	var state syscall.Stat_t
	if err := syscall.Fstat(int(node.Fd()), &state); err != nil || state.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxDeviceNumber(uint64(state.Rdev)) != number {
		return loopFile{}, errors.New("squashfs loop node does not match the mounted device")
	}
	var status [232]byte
	const loopGetStatus64 = 0x4c05
	if err := blockIOCTL(node, loopGetStatus64, unsafe.Pointer(&status[0])); err != nil {
		return loopFile{}, err
	}
	mountID, err := linuxFileMountID(backing)
	return loopFile{inode: binary.LittleEndian.Uint64(status[8:]), device: linuxDeviceNumber(binary.LittleEndian.Uint64(status[:])), mountID: mountID, readOnly: wholeReadOnlyLoop(status)}, err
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

func checkSourceTree(root *os.Root) error {
	if err := verifyInstallDirectories(root); err != nil {
		return fmt.Errorf("unsafe installation source: %w", err)
	}
	if info, err := root.Lstat("etc/fstab"); !errors.Is(err, os.ErrNotExist) && (err != nil || !info.Mode().IsRegular()) {
		return errors.New("source fstab is not a regular file")
	}
	for _, directory := range installMountDirectories {
		if _, err := root.Lstat(directory); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := verifyEmptyInstallMount(root, directory); err != nil {
			return err
		}
	}
	for _, executable := range installExecutables {
		info, err := root.Stat(executable)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("installation source is missing executable %s", executable)
		}
	}
	for _, forbidden := range []string{registrationRelative, registryRelative, linuxPoolDirectory, "var/lib/cloudos-fleet/state.json"} {
		if _, err := root.Lstat(forbidden); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("installation requires a clean source without %s", forbidden)
		}
	}
	return nil
}

var installMountDirectories = [...]string{"boot/efi", "mnt/cloudos-wincache"}

func verifyEmptyInstallMount(root *os.Root, directory string) error {
	if err := verifyMountDirectory(root, directory); err != nil {
		return err
	}
	mountDir, err := root.Open(directory)
	if err != nil {
		return err
	}
	entries, readErr := mountDir.Readdirnames(1)
	if len(entries) != 0 || readErr == nil {
		return errors.Join(fmt.Errorf("source mount directory %s is not empty", directory), mountDir.Close())
	}
	if errors.Is(readErr, io.EOF) {
		readErr = nil
	}
	return errors.Join(readErr, mountDir.Close())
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

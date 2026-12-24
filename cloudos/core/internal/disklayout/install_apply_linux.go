package disklayout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	blkReadPartitions = 0x125f
	blkLogicalSize    = 0x1268
	blkSize64         = 0x80081272
	blkDiskSequence   = 0x80081280
)

func checkInstallTools() error {
	if err := checkFormatTools(); err != nil {
		return err
	}
	return requireTools("/bin/lsblk", "/bin/findmnt", "/sbin/blkid", "/usr/bin/udevadm", "/bin/cp", "/sbin/mount.ntfs-3g", "/usr/bin/sbverify", "/usr/bin/grub-script-check", "/usr/bin/dpkg-query")
}

func checkFormatTools() error {
	return requireTools("/sbin/mkfs.fat", "/sbin/mkfs.ext4", "/sbin/mkntfs")
}

func requireTools(tools ...string) error {
	for _, tool := range tools {
		if info, err := os.Stat(tool); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("required installer tool is unavailable: %s", tool)
		}
	}
	return nil
}

func applyLinuxInstall(ctx context.Context, target installTarget) (identity Identity, resultErr error) {
	phase := ""
	defer func() {
		if resultErr != nil && phase != "" {
			identity = Identity{}
			resultErr = fmt.Errorf("installation stopped during %s; the selected target may be partially initialized, and no automatic erase or retry was performed: %w", phase, resultErr)
		}
	}()
	root, err := os.Open(target.SourceRoot)
	if err != nil {
		return Identity{}, err
	}
	defer root.Close()
	if actual, err := linuxFileMountID(root); err != nil || actual != target.sourceMountID {
		return Identity{}, errors.New("installation source changed since confirmation")
	}
	input, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", root.Fd()))
	if err != nil {
		return Identity{}, err
	}
	defer input.Close()
	if err := recheckInstallSource(ctx, target, input); err != nil {
		return Identity{}, err
	}
	cmdline, err := target.fleetCmdline(os.ReadFile)
	if err != nil {
		return Identity{}, err
	}
	boot, err := loadDebianBoot(input)
	if err != nil {
		return Identity{}, err
	}
	if boot.fingerprint() != target.bootFingerprint {
		return Identity{}, errors.New("signed Debian boot files changed since confirmation")
	}
	if err := verifyDebianBootSource(ctx, input, root, boot); err != nil {
		return Identity{}, err
	}
	ids := newGPTIDs()
	if err := verifyGRUBScript(ctx, boot, ids.Identity); err != nil {
		return Identity{}, err
	}
	disk, err := os.OpenFile(target.TargetDisk, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_EXCL|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Identity{}, fmt.Errorf("claim confirmed target disk exclusively: %w", err)
	}
	defer disk.Close()
	if err := syscall.Flock(int(disk.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return Identity{}, fmt.Errorf("lock target disk: %w", err)
	}
	if err := verifyOpenTarget(disk, target); err != nil {
		return Identity{}, err
	}
	stage, err := newInstallStage()
	if err != nil {
		return Identity{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.Remove(stage)) }()
	if !target.EraseExisting {
		if err := requireZeroDisk(ctx, disk, int64(target.Plan.TotalBytes)); err != nil {
			return Identity{}, err
		}
	}
	if err := verifyOpenTarget(disk, target); err != nil {
		return Identity{}, err
	}
	if present, err := linuxLocalDiskSequence(target.number); err != nil || present != target.diskSeq {
		return Identity{}, errors.New("confirmed disk is no longer present and writable")
	}
	if err := recheckInstallSource(ctx, target, input); err != nil {
		return Identity{}, err
	}
	if err := recheckClaimedInstallTarget(ctx, disk, target); err != nil {
		return Identity{}, err
	}
	if target.UEFIReady {
		state, err := inspectInstallFirmware()
		if err != nil || state.fingerprint() != target.firmwareFingerprint {
			return Identity{}, errors.Join(errors.New("UEFI boot state changed before target writes"), err)
		}
	}
	if err := verifyOpenTarget(disk, target); err != nil {
		return Identity{}, err
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	if target.EraseExisting {
		phase = "explicit whole-disk erase"
		if err := zeroConfirmedDisk(ctx, disk, int64(target.Plan.TotalBytes)); err != nil {
			return Identity{}, err
		}
		if err := disk.Sync(); err != nil {
			return Identity{}, err
		}
	}
	phase = "GPT write and readback"
	if err := writeGPT(disk, target.Plan, target.LogicalSectorBytes, ids); err != nil {
		return Identity{}, err
	}
	if err := disk.Sync(); err != nil {
		return Identity{}, err
	}
	if err := verifyWrittenGPT(disk, target.Plan, target.LogicalSectorBytes, ids); err != nil {
		return Identity{}, err
	}
	if err := blockIOCTL(disk, blkReadPartitions, nil); err != nil {
		return Identity{}, fmt.Errorf("reread new GPT: %w", err)
	}
	if err := disk.Close(); err != nil {
		return Identity{}, err
	}
	phase = "partition identification and formatting"
	if err := linuxInstallCommand(ctx, "/usr/bin/udevadm", nil, "trigger", "--settle", "--action=change", "--subsystem-match=block", "--sysname-match="+filepath.Base(target.TargetDisk)); err != nil {
		return Identity{}, err
	}
	partitions, err := inspectNewPartitions(ctx, target, ids)
	if err != nil {
		return Identity{}, err
	}

	var pins [4]*os.File
	for index := range partitions {
		file, err := pinNewPartition(target, partitions[index], index)
		if err != nil {
			return Identity{}, err
		}
		pins[index] = file
		defer file.Close()
		if err := probePartitionSignatures(ctx, file, ""); err != nil {
			return Identity{}, fmt.Errorf("verify empty partition %d before formatting: %w", index+1, err)
		}
	}
	if err := formatNewPartitions(ctx, target, pins); err != nil {
		return Identity{}, err
	}
	phase = "system copy, boot files and filesystem readback"
	cloudBoot := ""
	if target.UEFIReady {
		cloudBoot = fmt.Sprintf("%04X", target.firmwareSlot)
	}
	if err := populateInstalledRoot(ctx, root, stage, ids.Identity, pins, boot, cloudBoot, cmdline); err != nil {
		return Identity{}, err
	}
	if target.UEFIReady {
		phase = "UEFI registration (system files staged; do not assume the default boot entry was installed)"
		if err := verifyInstalledBootTarget(ctx, target, ids, pins[0]); err != nil {
			return Identity{}, err
		}
		if err := registerInstallFirmware(ctx, target.firmwareFingerprint, target.firmwareSlot,
			cloudInstallBootOption(target.Plan, target.LogicalSectorBytes, ids.ESPPARTUUID), inspectInstallFirmware, writeInstallEFI); err != nil {
			return Identity{}, err
		}
	}
	return ids.Identity, nil
}

func recheckClaimedInstallTarget(ctx context.Context, disk *os.File, target installTarget) error {
	probe := linuxInspector()
	devices, err := probe.blockDevices(ctx)
	if err != nil {
		return err
	}
	mounts, err := probe.mountTable(ctx)
	if err != nil {
		return err
	}
	sourceDisks, mountID, err := inspectInstallSource(target.SourceRoot, mounts, devices)
	if err != nil || sourceDisks != target.sourceDisks || mountID != target.sourceMountID {
		return errors.Join(errors.New("installation source or protected disk ancestry changed"), err)
	}
	var selected *blockDevice
	for index := range devices {
		if devices[index].Number == target.number {
			if selected != nil {
				return errors.New("ambiguous confirmed target disk")
			}
			selected = &devices[index]
		}
	}
	if selected == nil {
		return errors.New("confirmed target disk disappeared")
	}
	if !target.EraseExisting {
		return verifyEmptyCandidate(*selected, mounts, sourceDisks)
	}
	if err := verifyEraseCandidate(*selected, mounts, sourceDisks); err != nil {
		return err
	}
	fingerprint, parts, err := inspectErasure(ctx, disk, target, *selected)
	if err != nil || fingerprint != target.partitionFingerprint || !slices.Equal(parts, target.ExistingPartitions) {
		return errors.Join(errors.New("existing target partitions changed after confirmation"), err)
	}
	return nil
}

func verifyInstalledBootTarget(ctx context.Context, target installTarget, ids gptIDs, esp *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	disk, err := os.OpenFile(target.TargetDisk, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer disk.Close()
	if err := verifyOpenTarget(disk, target); err != nil {
		return err
	}
	if err := verifyWrittenGPT(disk, target.Plan, target.LogicalSectorBytes, ids); err != nil {
		return err
	}
	number, err := linuxSourceDevice(esp.Name())
	if err != nil {
		return err
	}
	return verifyPinnedDisk(esp, number, target.diskSeq)
}

func recheckInstallSource(ctx context.Context, target installTarget, root *os.Root) error {
	table, err := linuxInspector().mountTable(ctx)
	if err != nil {
		return err
	}
	entry, err := exactInstallSourceMount(target.SourceRoot, table)
	if err != nil {
		return err
	}
	visible, err := linuxMountID(target.SourceRoot)
	if err != nil || visible != target.sourceMountID || entry.ID != target.sourceMountID {
		return errors.New("installation source mount changed since confirmation")
	}
	return checkSourceTree(root)
}

func verifyOpenTarget(file *os.File, target installTarget) error {
	if err := verifyPinnedDisk(file, target.number, target.diskSeq); err != nil {
		return err
	}
	var size uint64
	var sector uint32
	if err := blockIOCTL(file, blkSize64, unsafe.Pointer(&size)); err != nil || size != target.Plan.TotalBytes {
		return errors.New("opened block device capacity no longer matches the confirmed preview")
	}
	if err := blockIOCTL(file, blkLogicalSize, unsafe.Pointer(&sector)); err != nil || uint64(sector) != target.LogicalSectorBytes {
		return errors.New("opened block device logical sector size no longer matches the confirmed preview")
	}
	return nil
}

func verifyPinnedDisk(file *os.File, number, expectedSequence string) error {
	var state syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &state); err != nil {
		return err
	}
	if state.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxDeviceNumber(uint64(state.Rdev)) != number {
		return errors.New("opened file is not the confirmed block device")
	}
	var diskSequence uint64
	if err := blockIOCTL(file, blkDiskSequence, unsafe.Pointer(&diskSequence)); err != nil || strconv.FormatUint(diskSequence, 10) != expectedSequence {
		return errors.New("opened block device is not from the confirmed disk instance")
	}
	return nil
}

func inspectNewPartitions(ctx context.Context, target installTarget, ids gptIDs) ([4]blockDevice, error) {
	var partitions [4]blockDevice
	if err := linuxInstallCommand(ctx, "/usr/bin/udevadm", nil, "settle", "--timeout=20"); err != nil {
		return partitions, err
	}
	devices, err := linuxInspector().blockDevices(ctx)
	if err != nil {
		return partitions, err
	}
	var disk *blockDevice
	for index := range devices {
		if devices[index].Number == target.number {
			if disk != nil {
				return partitions, errors.New("ambiguous target after GPT reread")
			}
			disk = &devices[index]
		}
	}
	if disk == nil || !disk.localWritableDisk() || disk.TableType != "gpt" || !strings.EqualFold(disk.TableGUID, ids.DiskGUID) || len(disk.Children) != len(partitions) {
		return partitions, errors.New("kernel inventory did not confirm the four newly created GPT partitions")
	}
	if err := verifyUniqueDevices(devices, *disk); err != nil {
		return partitions, err
	}
	parent, err := linuxBlockLocation(disk.Number, false)
	if err != nil {
		return partitions, err
	}
	guids := [4]string{ids.ESPPARTUUID, ids.msr, ids.CloudPARTUUID, ids.CachePARTUUID}
	for _, part := range disk.Children {
		actual, err := linuxBlockLocation(part.Number, true)
		if err != nil || part.Type != "part" || filepath.Dir(actual.path) != parent.path || actual.partition > len(guids) || actual.partition < 1 ||
			part.Filesystem != "" || !part.reportsParentGPT(*disk) || len(part.Children) != 0 || !explicitlyFalse(part.ReadOnly) {
			return partitions, errors.New("new partition parent or filesystem state is not verified")
		}
		index := actual.partition - 1
		plan := target.Plan.Partitions[index]
		if partitions[index].Number != "" || !strings.EqualFold(guids[index], part.PartGUID) || !strings.EqualFold(plan.TypeGUID, part.PartType) ||
			part.SizeBytes != plan.SizeBytes || part.Start512 != plan.OffsetBytes/512 {
			return partitions, fmt.Errorf("partition %d does not match the confirmed GPT geometry and GUID", index+1)
		}
		partitions[index] = part
	}
	table, err := linuxInspector().mountTable(ctx)
	if err != nil {
		return partitions, err
	}
	for _, entry := range table {
		if entry.Number == disk.Number || slices.ContainsFunc(partitions[:], func(part blockDevice) bool { return part.Number == entry.Number }) {
			return partitions, errors.New("new disk was unexpectedly mounted before formatting")
		}
	}
	return partitions, nil
}

func pinNewPartition(target installTarget, part blockDevice, index int) (*os.File, error) {
	if !deviceName(part.Name) {
		return nil, errors.New("new partition has an invalid kernel device name")
	}
	flags := os.O_RDWR
	if index == 1 {
		flags = os.O_RDONLY
	}
	file, err := os.OpenFile("/dev/"+part.Name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := verifyPinnedDisk(file, part.Number, target.diskSeq); err != nil {
		file.Close()
		return nil, err
	}
	var size uint64
	if err := blockIOCTL(file, blkSize64, unsafe.Pointer(&size)); err != nil || size != target.Plan.Partitions[index].SizeBytes {
		file.Close()
		return nil, errors.New("partition no longer has the confirmed capacity")
	}
	return file, nil
}

func formatNewPartitions(ctx context.Context, target installTarget, parts [4]*os.File) error {
	for _, format := range []struct {
		part       int
		executable string
		arguments  []string
	}{
		{0, "/sbin/mkfs.fat", []string{"-F", "32", "-n", "ESP", "/proc/self/fd/3"}},
		{2, "/sbin/mkfs.ext4", []string{"-q", "-L", "CLOUDOS", "-E", "nodiscard", "/proc/self/fd/3"}},
		{3, "/sbin/mkntfs", []string{"-Q", "-L", "WINCACHE", "-s", strconv.FormatUint(target.LogicalSectorBytes, 10), "-p", strconv.FormatUint(target.Plan.Partitions[3].OffsetBytes/target.LogicalSectorBytes, 10), "/proc/self/fd/3"}},
	} {
		if err := linuxInstallCommand(ctx, format.executable, []*os.File{parts[format.part]}, format.arguments...); err != nil {
			return fmt.Errorf("format new partition %d: %w", format.part+1, err)
		}
		if err := parts[format.part].Sync(); err != nil {
			return err
		}
	}
	return nil
}

func newInstallStage() (string, error) {
	run, err := os.OpenRoot("/run")
	if err != nil {
		return "", err
	}
	defer run.Close()
	if err := verifyMountDirectory(run, "."); err != nil {
		return "", err
	}
	return os.MkdirTemp("/run", "cloudos-install-")
}

func verifyGRUBScript(ctx context.Context, boot debianBoot, identity Identity) (resultErr error) {
	script, err := boot.config(identity)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp("/run", ".cloudos-grub-config-")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close(), os.Remove(file.Name())) }()
	if _, err := file.WriteString(script); err != nil {
		return err
	}
	return linuxInstallCommand(ctx, "/usr/bin/grub-script-check", nil, file.Name())
}

func populateInstalledRoot(ctx context.Context, source *os.File, stage string, identity Identity, parts [4]*os.File, boot debianBoot, cloudBoot, cmdline string) (resultErr error) {
	if err := mountNewPartition(parts[2], stage, "ext4", ""); err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, syscall.Unmount(stage, 0)) }()
	if err := linuxInstallCommand(ctx, "/bin/cp", []*os.File{source}, "-a", "-x", "--", "/proc/self/fd/3/.", stage); err != nil {
		return fmt.Errorf("copy persistent CloudOS root: %w", err)
	}
	installed, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer installed.Close()
	if err := verifyInstallDirectories(installed); err != nil {
		return err
	}
	if err := prepareInstalledFstab(installed); err != nil {
		return err
	}
	if err := prepareInstallMounts(installed); err != nil {
		return err
	}
	esp := filepath.Join(stage, "boot", "efi")
	if err := mountNewPartition(parts[0], esp, "vfat", "umask=0077"); err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, syscall.Unmount(esp, 0)) }()
	cache := filepath.Join(stage, "mnt", "cloudos-wincache")
	cacheArgs := []string{"/proc/self/fd/3", cache, "-o", "rw,nosuid,nodev,uid=0,gid=0,umask=0077,norecover"}
	if err := linuxInstallCommand(ctx, "/sbin/mount.ntfs-3g", []*os.File{parts[3]}, cacheArgs...); err != nil {
		if mounted, _ := linuxMountID(cache); mounted != 0 {
			if parent, _ := linuxMountID(stage); mounted != parent {
				err = errors.Join(err, syscall.Unmount(cache, 0))
			}
		}
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, syscall.Unmount(cache, 0)) }()
	for _, index := range []int{0, 2, 3} {
		if err := linuxInstallCommand(ctx, "/usr/bin/udevadm", nil, "trigger", "--settle", "--action=change", "--subsystem-match=block", "--sysname-match="+filepath.Base(parts[index].Name())); err != nil {
			return err
		}
	}
	if err := ValidateInstalled(ctx, Mounts{ESP: esp, Cloud: stage, Cache: cache}, identity); err != nil {
		return fmt.Errorf("verify staged topology: %w", err)
	}
	if initramfs, err := hashInstallFile(installed, "boot/initrd.img-"+boot.version); err != nil || initramfs != boot.initramfsSum {
		return errors.Join(errors.New("copied CloudOS initramfs differs from the confirmed source"), err)
	}
	if kernel, err := readBootEFI(installed, "boot/vmlinuz-"+boot.version); err != nil {
		return fmt.Errorf("verify copied CloudOS kernel: %w", err)
	} else if sha256.Sum256(kernel) != boot.kernelSum {
		return errors.New("copied CloudOS kernel differs from the confirmed signed source")
	}
	espRoot, err := os.OpenRoot(esp)
	if err != nil {
		return err
	}
	defer espRoot.Close()
	if err := boot.stage(espRoot, identity); err != nil {
		return fmt.Errorf("stage signed Debian boot chain on the new ESP: %w", err)
	}
	if err := installed.MkdirAll(filepath.Join(strings.TrimPrefix(nativeMounts.Cache, "/"), controlRelative), 0700); err != nil {
		return err
	}
	if err := writeInstalledConfig(installed, identity, cloudBoot, cmdline); err != nil {
		return err
	}
	poolID, err := linuxPoolIdentity(identity, parts[2])
	if err != nil {
		return err
	}
	p3Mount, err := linuxMountID(stage)
	if err != nil {
		return err
	}
	if err := createLinuxPool(installed, p3Mount, poolID); err != nil {
		return fmt.Errorf("register new P3 Linux pool: %w", err)
	}
	for _, filesystem := range []string{cache, esp, stage} {
		if err := syncInstalledFilesystem(filesystem); err != nil {
			return err
		}
	}
	config, err := boot.config(identity)
	if err != nil {
		return err
	}
	expected := map[string][]byte{
		"EFI/debian/shimx64.efi":       boot.shim,
		"EFI/debian/grubx64.efi":       boot.grub,
		"EFI/debian/grub.cfg":          []byte(config),
		"EFI/debian/cloudos-linux.env": emptyLinuxEnv(),
	}
	if len(boot.defaultBootSelector) > 0 {
		expected["EFI/CloudOS/defaultboot.efi"] = boot.defaultBootSelector
	}
	for name, want := range expected {
		data, err := espRoot.ReadFile(name)
		if err != nil || !bytes.Equal(data, want) {
			return errors.Join(fmt.Errorf("installed EFI file %s failed readback", name), err)
		}
	}
	input, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", source.Fd()))
	if err != nil {
		return err
	}
	defer input.Close()
	if err := verifyInstalledExecutables(input, installed); err != nil {
		return err
	}
	return ctx.Err()
}

func syncInstalledFilesystem(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	const syncfsAMD64 = 306
	_, _, errno := syscall.Syscall(syncfsAMD64, dir.Fd(), 0, 0)
	if errno != 0 {
		return fmt.Errorf("sync installed filesystem: %w", errno)
	}
	return nil
}

func mountNewPartition(file *os.File, target, filesystem, options string) error {
	source := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	if err := syscall.Mount(source, target, filesystem, syscall.MS_NODEV|syscall.MS_NOSUID, options); err != nil {
		return fmt.Errorf("mount new %s partition: %w", filesystem, err)
	}
	return nil
}

func verifyMountDirectory(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return fmt.Errorf("directory %q must be root-owned, non-symlink and not writable by group or others", name)
	}
	return nil
}

func prepareInstalledFstab(root *os.Root) error {
	info, err := root.Lstat("etc/fstab")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("source fstab is not a regular file")
	}
	return root.Remove("etc/fstab")
}

func prepareInstallMounts(root *os.Root) error {
	for _, directory := range installMountDirectories {
		if err := root.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := verifyEmptyInstallMount(root, directory); err != nil {
			return err
		}
	}
	return nil
}

func linuxInstallCommand(ctx context.Context, executable string, files []*os.File, arguments ...string) error {
	command := exec.CommandContext(ctx, executable, arguments...)
	command.ExtraFiles = files
	command.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	command.WaitDelay = 5 * time.Second
	command.Stdout = os.Stderr
	command.Stderr = os.Stderr
	err := command.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(executable), err)
	}
	return nil
}

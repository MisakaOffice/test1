package oscapture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	ntfsCat   = "/usr/bin/ntfscat"
	ntfsInfo  = "/usr/bin/ntfsinfo"
	ntfsProbe = "/usr/bin/ntfs-3g.probe"
	ntfsList  = "/usr/bin/ntfsls"
	debugfs   = "/usr/sbin/debugfs"
)

type sourcePin struct{ disk, volume *os.File }

func (pin sourcePin) close() {
	_ = pin.volume.Close()
	_ = pin.disk.Close()
}

func openBlock(device block, exclusive bool) (*os.File, error) {
	if !devicePath.MatchString(device.Path) {
		return nil, errors.New("invalid block device path")
	}
	flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK
	if exclusive {
		flags |= syscall.O_EXCL
	}
	file, err := os.OpenFile(device.Path, flags, 0)
	if err != nil {
		return nil, err
	}
	if err := verifyBlock(file, device); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func verifyBlock(file *os.File, device block) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Mode&syscall.S_IFMT != syscall.S_IFBLK || deviceNum(stat.Rdev) != device.Number {
		return errors.New("selected device node no longer refers to the expected block device")
	}
	var size uint64
	command := uintptr(0x80081272)
	switch runtime.GOARCH {
	case "386", "arm", "mips", "mipsle":
		command = 0x80041272
	case "mips64", "mips64le", "ppc64", "ppc64le":
		command = 0x40081272
	}
	_, _, code := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), command, uintptr(unsafe.Pointer(&size)))
	if code != 0 || size != uint64(device.Size) {
		return errors.New("selected block device size could not be revalidated")
	}
	number, err := blockDeviceNumber(device.Path)
	if err != nil || number != device.Number {
		return errors.New("selected block path was replaced")
	}
	return nil
}

func verifyDiskFD(file *os.File, disk physical) error {
	if err := verifyGeneration(disk); err != nil {
		return err
	}
	if err := verifyBlock(file, disk.block); err != nil {
		return err
	}
	var sequence uint64
	command := uintptr(0x80081280)
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le":
		command = 0x40081280
	}
	_, _, code := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), command, uintptr(unsafe.Pointer(&sequence)))
	if code != 0 || strconv.FormatUint(sequence, 10) != disk.sequence {
		return errors.New("selected disk was disconnected or replaced")
	}
	return nil
}

func (pin sourcePin) recheck(source sourceEntry) error {
	if err := verifyDiskFD(pin.disk, source.disk); err != nil {
		return err
	}
	if err := verifyBlock(pin.volume, source.volume); err != nil {
		return err
	}
	if _, err := partitionSysPath(source.disk, source.volume); err != nil {
		return err
	}
	return idleDisk(source.disk, "")
}

func fdPath(file *os.File) string { return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), file.Fd()) }

func openSource(entry sourceEntry) (sourcePin, error) {
	if err := idleDisk(entry.disk, ""); err != nil {
		return sourcePin{}, err
	}
	disk, err := openBlock(entry.disk.block, true)
	if err != nil {
		return sourcePin{}, fmt.Errorf("cannot claim the source disk exclusively (read-only): %w", err)
	}
	volume, err := openBlock(entry.volume, false)
	if err != nil {
		disk.Close()
		return sourcePin{}, err
	}
	pin := sourcePin{disk, volume}
	if err := pin.recheck(entry); err != nil {
		pin.close()
		return sourcePin{}, err
	}
	return pin, nil
}

func detectSystem(ctx context.Context, entry sourceEntry) (System, bool) {
	system := entry.System
	if system.Filesystem == "bitlocker" {
		system.Reason = "BitLocker volume cannot be inspected; decrypt it in Windows first"
		return system, true
	}
	if system.Kind == "linux" {
		pin, err := openSource(entry)
		if err != nil {
			return system, false
		}
		defer pin.close()
		for _, command := range []string{"cat /usr/lib/os-release", "cat /etc/os-release"} {
			data, err := toolOutput(ctx, 16<<10, debugfs, "-R", command, fdPath(pin.volume))
			if err != nil {
				continue
			}
			if version, ok := linuxRelease(data); ok {
				system.Version, system.Reason = version, "Linux discovery only; native Linux capture and boot are not supported"
				return system, true
			}
		}
		return system, false
	}
	pin, version, err := pinWindows(ctx, entry)
	if err != nil {
		if version == "" {
			return system, false
		}
		system.Version, system.Reason = version, err.Error()
		return system, true
	}
	defer pin.close()
	system.Version = version
	if err := captureTools(); err != nil {
		system.Reason = err.Error()
	} else {
		system.CanExport = true
	}
	return system, true
}

func pinWindows(ctx context.Context, entry sourceEntry) (pin sourcePin, version string, retErr error) {
	if entry.Filesystem != "ntfs" {
		return pin, "", errors.New("BitLocker and other encrypted Windows volumes are unsupported")
	}
	pin, err := openSource(entry)
	if err != nil {
		return pin, "", err
	}
	defer func() {
		if retErr != nil {
			pin.close()
		}
	}()
	path := fdPath(pin.volume)
	loader, err := toolOutput(ctx, 8<<20, ntfsCat, path, "/Windows/System32/winload.efi")
	if err != nil {
		return pin, "", errors.New("could not find a readable Windows EFI loader on the selected NTFS volume")
	}
	version, err = windowsVersion(loader)
	if err != nil {
		return pin, "Windows (unverified)", err
	}
	hive, err := readToolPrefix(ctx, 4096, ntfsCat, path, "/Windows/System32/config/SYSTEM")
	if err != nil || string(hive[:4]) != "regf" || le.Uint32(hive[4:]) != le.Uint32(hive[8:]) {
		return pin, version, errors.New("Windows SYSTEM hive is missing or needs recovery; fully shut down Windows")
	}
	if entry.disk.Sector != sector512 || entry.volume.Sector != sector512 {
		return pin, version, errors.New("only 512-byte logical sector Windows volumes are supported")
	}
	table, err := readGPT(pin.disk, entry.disk.Size, entry.disk.Sector)
	if err != nil {
		return pin, version, err
	}
	if !strings.EqualFold(table.id.String(), entry.disk.PTUUID) {
		return pin, version, errors.New("physical disk GPT identity changed")
	}
	if !slices.ContainsFunc(table.parts, func(part partition) bool { return strings.EqualFold(part.kind.String(), espType) }) {
		return pin, version, errors.New("Windows source requires a GPT disk with an EFI System Partition")
	}
	if slices.ContainsFunc(table.parts, func(part partition) bool {
		return slices.Contains([]string{"5808c8aa-7e8f-42e0-85d2-e1e90434cfb3", "af9b60a0-1431-4f62-bc68-3311714a69ad", "e75caf8f-f680-4cee-afa3-b001e56efc2d"}, strings.ToLower(part.kind.String()))
	}) {
		return pin, version, errors.New("Windows dynamic disks and Storage Spaces are not supported")
	}
	sys, err := partitionSysPath(entry.disk, entry.volume)
	if err != nil {
		return pin, version, err
	}
	startText, startErr := readSys(sys, "start")
	partText, partErr := readSys(sys, "partition")
	start, parseStart := strconv.ParseInt(startText, 10, 54)
	part, parsePart := strconv.ParseUint(partText, 10, 32)
	if startErr != nil || partErr != nil || parseStart != nil || parsePart != nil || start <= 0 || part == 0 {
		return pin, version, errors.New("cannot establish source partition number or start")
	}
	if err := requireMatchingPartition(table, uint32(part), strings.ToLower(entry.volume.PartUUID), start*sector512, entry.SizeBytes); err != nil {
		return pin, version, err
	}
	if _, err := ntfsBootPair(pin.volume, entry.SizeBytes); err != nil {
		return pin, version, err
	}
	if err := checkNTFS(ctx, path); err != nil {
		return pin, version, err
	}
	return pin, version, pin.recheck(entry)
}

func checkNTFS(ctx context.Context, path string) error {
	if err := runTool(ctx, ntfsProbe, "--readonly", path); err != nil {
		return fmt.Errorf("read-only NTFS probe refused the volume; fully shut down Windows and disable Fast Startup: %w", err)
	}
	info, err := toolOutput(ctx, 128<<10, ntfsInfo, "--mft", path)
	if err != nil {
		return err
	}
	if err := cleanNTFSInfo(info); err != nil {
		return err
	}
	root, err := toolOutput(ctx, 1<<20, ntfsList, "--all", "--system", "--path", "/", path)
	if err != nil {
		return err
	}
	var found bool
	for name := range strings.SplitSeq(string(root), "\n") {
		if !strings.EqualFold(name, "hiberfil.sys") {
			continue
		}
		if found {
			return errors.New("ambiguous NTFS hibernation file")
		}
		found = true
		prefix, err := readToolPrefix(ctx, 4096, ntfsCat, path, "/"+name)
		if err != nil || !allByte(prefix, 0) {
			return errors.New("NTFS is hibernated or hibernation state is unknown; resume Windows and perform a full shutdown")
		}
	}
	logInfo, err := toolOutput(ctx, 128<<10, ntfsInfo, "--inode", "2", path)
	if err != nil {
		return err
	}
	size, err := journalSize(logInfo)
	if err != nil {
		return err
	}
	return readToolStream(ctx, ntfsCat, func(reader io.Reader) error { return checkJournalStream(reader, size) }, "--inode", "2", path)
}

func readToolStream(ctx context.Context, tool string, use func(io.Reader) error, args ...string) error {
	command := systemCommand(ctx, tool, args...)
	stderr := &limitedOutput{limit: 2048}
	command.Stderr = stderr
	pipe, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	defer pipe.Close()
	if err := command.Start(); err != nil {
		return err
	}
	readErr := use(pipe)
	if readErr != nil {
		_ = command.Process.Kill()
	}
	waitErr := command.Wait()
	if readErr != nil || waitErr != nil || ctx.Err() != nil || stderr.Len() != 0 {
		return fmt.Errorf("NTFS $LogFile could not be verified: %w %s", errors.Join(readErr, waitErr, ctx.Err()), stderr.String())
	}
	return nil
}

func readToolPrefix(ctx context.Context, length int, tool string, args ...string) ([]byte, error) {
	command := systemCommand(ctx, tool, args...)
	stderr := &limitedOutput{limit: 2048}
	command.Stderr = stderr
	pipe, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		pipe.Close()
		return nil, err
	}
	data := make([]byte, length)
	_, readErr := io.ReadFull(pipe, data)
	killErr := command.Process.Kill()
	_ = pipe.Close()
	waitErr := command.Wait()
	if readErr != nil || ctx.Err() != nil || killErr != nil && waitErr != nil || stderr.Len() != 0 {
		return nil, fmt.Errorf("cannot read verified prefix using %s: %w %s", tool, errors.Join(readErr, ctx.Err(), waitErr), stderr.String())
	}
	return data, nil
}

func checkDestination(ctx context.Context, target targetEntry) error {
	if err := idleDisk(target.disk, ""); err != nil {
		return err
	}
	disk, err := openBlock(target.disk.block, true)
	if err != nil {
		return fmt.Errorf("cannot claim the target disk for read-only preflight: %w", err)
	}
	defer disk.Close()
	if err := verifyDiskFD(disk, target.disk); err != nil {
		return err
	}
	volume := disk
	if target.volume.Number != target.disk.Number {
		if _, err := partitionSysPath(target.disk, target.volume); err != nil {
			return err
		}
		volume, err = openBlock(target.volume, false)
		if err != nil {
			return err
		}
		defer volume.Close()
	}
	switch target.Filesystem {
	case "ntfs":
		return checkNTFS(ctx, fdPath(volume))
	case "exfat":
		boot := make([]byte, 512)
		if err := readExact(volume, boot, 0); err != nil {
			return err
		}
		if string(boot[3:11]) != "EXFAT   " || le.Uint16(boot[510:]) != 0xaa55 || le.Uint16(boot[106:]) != 0 || boot[110] != 1 {
			return errors.New("exFAT destination is dirty, degraded, or unsupported; repair and safely eject it before capture")
		}
	case "ext4":
		superblock := make([]byte, 1024)
		if err := readExact(volume, superblock, 1024); err != nil {
			return err
		}
		if le.Uint16(superblock[56:]) != 0xef53 || le.Uint16(superblock[58:]) != 1 || le.Uint32(superblock[96:])&4 != 0 {
			return errors.New("ext4 destination is dirty or needs journal recovery; check it before capture")
		}
	default:
		return errors.New("unsupported destination filesystem")
	}
	return ctx.Err()
}

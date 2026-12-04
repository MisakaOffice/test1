package disklayout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func ValidateInstalled(ctx context.Context, mounts Mounts, expected Identity) error {
	return validateInstalled(ctx, mounts, expected, linuxInspector())
}

func linuxInspector() installedInspector {
	return installedInspector{
		run:          runLinuxInspection,
		block:        linuxBlockLocation,
		mountID:      linuxMountID,
		sourceDevice: linuxSourceDevice,
		partition:    probeInstalledPartition,
	}
}

func probeInstalledPartition(ctx context.Context, part blockDevice) error {
	if !deviceName(part.Name) {
		return errors.New("invalid partition device name")
	}
	file, err := os.OpenFile("/dev/"+part.Name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &stat); err != nil {
		return err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxDeviceNumber(uint64(stat.Rdev)) != part.Number {
		return errors.New("partition device does not match the kernel inventory")
	}
	return probePartitionSignatures(ctx, file, part.Filesystem)
}

func probePartitionSignatures(ctx context.Context, file *os.File, filesystem string) error {
	command := exec.CommandContext(ctx, "/sbin/blkid", "-p", "-D", "-o", "export", "/proc/self/fd/3")
	command.ExtraFiles = []*os.File{file}
	command.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err := ctx.Err(); err != nil {
		return err
	}
	var exit *exec.ExitError
	if stderr.Len() != 0 || err != nil && !errors.As(err, &exit) {
		return fmt.Errorf("cannot read partition signatures with blkid: %v %.200s", err, stderr.String())
	}
	return verifyPartitionProbe(output, command.ProcessState.ExitCode(), filesystem)
}

func verifyPartitionProbe(output []byte, status int, filesystem string) error {
	if filesystem == "" && status == 2 && len(output) == 0 {
		return nil
	}
	if status != 0 {
		return fmt.Errorf("partition signatures not verified (blkid exit %d)", status)
	}
	var observed string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(output), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return errors.New("malformed partition signature probe")
		}
		switch key {
		case "PTTYPE", "PTUUID":
			return errors.New("partition contains an independent partition table")
		case "TYPE":
			if observed != "" || value == "" {
				return errors.New("ambiguous partition filesystem signatures")
			}
			observed = value
		}
	}
	if filesystem == "" || observed != filesystem {
		return errors.New("partition filesystem signature does not match the expected state")
	}
	return nil
}

func runLinuxInspection(ctx context.Context, tool string, arguments ...string) ([]byte, error) {
	switch tool {
	case "lsblk", "findmnt":
	default:
		return nil, fmt.Errorf("unsupported inspection tool %q", tool)
	}
	command := exec.CommandContext(ctx, "/bin/"+tool, arguments...)
	command.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	out, err := command.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

func linuxBlockLocation(number string, partition bool) (blockLocation, error) {
	if !deviceNumberPattern.MatchString(number) {
		return blockLocation{}, errors.New("invalid device number")
	}
	location, err := filepath.EvalSymlinks("/sys/dev/block/" + number)
	if err != nil {
		return blockLocation{}, err
	}
	contents, err := os.ReadFile(filepath.Join(location, "partition"))
	if !partition && errors.Is(err, os.ErrNotExist) {
		return blockLocation{path: location}, nil
	}
	if err != nil {
		return blockLocation{}, err
	}
	ordinal, err := strconv.Atoi(strings.TrimSpace(string(contents)))
	if !partition || err != nil || ordinal <= 0 {
		return blockLocation{}, errors.New("unexpected sysfs partition number")
	}
	return blockLocation{path: location, partition: ordinal}, nil
}

func linuxMountID(target string) (uint64, error) {
	canonical, err := filepath.EvalSymlinks(target)
	if err != nil {
		return 0, err
	}
	if canonical != target {
		return 0, errors.New("mount path traverses a symbolic link")
	}
	const linuxPathOnly = 0x200000
	file, err := os.OpenFile(target, linuxPathOnly|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	actual, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", file.Fd()))
	if err != nil || actual != target {
		return 0, errors.New("opened directory is not the requested mount path")
	}
	return linuxFileMountID(file)
}

func linuxFileMountID(file *os.File) (uint64, error) {
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", file.Fd()))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(info), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		}
	}
	return 0, errors.New("kernel file descriptor has no mount ID")
}

func linuxSourceDevice(source string) (string, error) {
	if !cleanAbsolutePath(source) || !strings.HasPrefix(source, "/dev/") {
		return "", errors.New("mount source is not a device path")
	}
	var info syscall.Stat_t
	if err := syscall.Stat(source, &info); err != nil {
		return "", err
	}
	if info.Mode&syscall.S_IFMT != syscall.S_IFBLK {
		return "", errors.New("mount source is not a block device")
	}
	return linuxDeviceNumber(uint64(info.Rdev)), nil
}

func linuxDeviceNumber(number uint64) string {
	major := (number>>8)&0xfff | (number>>32)&0xfffff000
	minor := number&0xff | (number>>12)&0xffffff00
	return fmt.Sprintf("%d:%d", major, minor)
}

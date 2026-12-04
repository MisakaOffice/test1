package desktopvolume

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const efiVariables = "/sys/firmware/efi/efivars/"
const efiGlobal = "-8be4df61-93ca-11d2-aa0d-00e098032b8c"

func (volume Volume) Check(ctx context.Context) error {
	layout, err := volume.checkedLayout(ctx)
	if err != nil {
		return err
	}
	defer layout.repository.Close()
	file, err := layout.pin(false)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = readNTFS(file, layout.size(), layout.sector)
	return err
}

func (volume Volume) checkedLayout(ctx context.Context) (*linuxLayout, error) {
	layout, err := inspectLayout(ctx, volume.Profile)
	if err != nil {
		return nil, err
	}
	_, err = checkBoot(volume.Profile, layout.espGPT, readEFI, nil)
	if err != nil {
		layout.repository.Close()
		return nil, err
	}
	return layout, nil
}

func (volume Volume) CheckOffline(ctx context.Context) error {
	layout, err := volume.checkedLayout(ctx)
	if err != nil {
		return err
	}
	defer layout.repository.Close()
	target, err := layout.pin(false)
	if err != nil {
		return err
	}
	defer target.Close()
	if _, err = readNTFS(target, layout.size(), layout.sector); err != nil {
		return err
	}
	return probeNTFS(ctx, target)
}

func (volume Volume) Capture(ctx context.Context, output *os.File, report func(done, total int64)) error {
	layout, err := volume.checkedLayout(ctx)
	if err != nil {
		return err
	}
	defer layout.repository.Close()
	state, err := layout.snapshotFile(output, true)
	if err != nil {
		return err
	}
	if state.Size != 0 {
		return errors.New("capture requires a new empty repository file")
	}
	if _, err = output.Seek(0, io.SeekStart); err != nil {
		return err
	}
	space := spaceWriter{Writer: output, available: func() (uint64, error) { return availableBytes(output) }}
	if err = space.check(1); err != nil {
		return err
	}
	target, err := layout.pin(false)
	if err != nil {
		return err
	}
	defer target.Close()
	if _, err = readNTFS(target, layout.size(), layout.sector); err != nil {
		return err
	}
	if err = probeNTFS(ctx, target); err != nil {
		return err
	}
	size := layout.size()
	return captureRaw(ctx, space, io.NewSectionReader(target, 0, size), size, report, func() error {
		if err := output.Sync(); err != nil {
			return err
		}
		return space.check(0)
	})
}

func (volume Volume) Restore(ctx context.Context, input *os.File, expectedSHA string) error {
	return volume.RestoreWithProgress(ctx, input, expectedSHA, nil)
}

func (volume Volume) RestoreWithProgress(ctx context.Context, input *os.File, expectedSHA string, report func(string, int64, int64)) error {
	progress := restoreProgress(report)
	layout, err := volume.checkedLayout(ctx)
	if err != nil {
		return err
	}
	defer layout.repository.Close()
	before, err := layout.snapshotFile(input, false)
	if err != nil {
		return err
	}
	if before.Size <= 0 {
		return errors.New("snapshot file is empty")
	}
	if err := syscall.Flock(int(input.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock published snapshot: %w", err)
	}
	defer syscall.Flock(int(input.Fd()), syscall.LOCK_UN)
	target, err := layout.pin(true)
	if err != nil {
		return err
	}
	defer target.Close()
	identity, err := readNTFS(target, layout.size(), layout.sector)
	if err != nil {
		return err
	}
	if err = probeNTFS(ctx, target); err != nil {
		return err
	}
	digest, err := validateSnapshotObserved(ctx, io.NewSectionReader(input, 0, before.Size), expectedSHA, identity, progress.forPhase("validate"))
	if err != nil {
		return err
	}
	if err = unchangedSnapshot(input, before); err != nil {
		return err
	}
	if err = errors.Join(layout.verifyPin(target), layout.offline()); err != nil {
		return err
	}
	if _, err = checkBoot(volume.Profile, layout.espGPT, readEFI, nil); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	progress.finishPhase("validate", identity.Size)
	writer := progress.track("apply", newRestoreWriter(target, identity.Size), identity.Size)
	if err = applySnapshot(ctx, writer, io.NewSectionReader(input, 0, before.Size), identity.Size, digest); err != nil {
		return fmt.Errorf("C: restore write did not complete: %w", err)
	}
	if err = unchangedSnapshot(input, before); err != nil {
		return err
	}
	progress.finishPhase("apply", identity.Size)
	flush := func() error {
		if err := target.Sync(); err != nil {
			return fmt.Errorf("sync restored C: %w", err)
		}
		if err := ioctl[uint64](target, blkFlush, nil); err != nil {
			return fmt.Errorf("flush restored C: before readback: %w", err)
		}
		return nil
	}
	return finishRestore(ctx, target, identity.Size, digest, progress, flush, func() error { return probeNTFS(ctx, target) })
}

func (volume Volume) Schedule(ctx context.Context) error {
	layout, err := volume.checkedLayout(ctx)
	if err != nil {
		return err
	}
	defer layout.repository.Close()
	target, err := layout.pin(false)
	if err != nil {
		return err
	}
	defer target.Close()
	if _, err = readNTFS(target, layout.size(), layout.sector); err != nil {
		return err
	}
	return scheduleBoot(volume.Profile, layout.espGPT, readEFI, func(number uint16) error {
		if err := errors.Join(layout.verifyPin(target), layout.offline(), ctx.Err()); err != nil {
			return err
		}
		_, err := linuxOutput(ctx, "/usr/bin/efibootmgr", nil, "--bootnext", fmt.Sprintf("%04X", number))
		return err
	})
}

func (layout *linuxLayout) size() int64 { return int64(layout.osGPT.Sectors * uint64(layout.sector)) }

func (layout *linuxLayout) snapshotFile(file *os.File, writing bool) (syscall.Stat_t, error) {
	var stat syscall.Stat_t
	if file == nil {
		return stat, errors.New("snapshot descriptor is required")
	}
	err := syscall.Fstat(int(file.Fd()), &stat)
	if err != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != 0 || stat.Mode&0022 != 0 || stat.Nlink != 1 || linuxNumber(uint64(stat.Dev)) != layout.repo.Number {
		return stat, errors.New("snapshot must be a protected regular file on the enrolled ext4 repository")
	}
	id, err := fileMountID(file)
	if err != nil || id != layout.mountID {
		return stat, errors.New("snapshot is not on the verified repository mount")
	}
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, file.Fd(), syscall.F_GETFL, 0)
	access := flags & syscall.O_ACCMODE
	if errno != 0 || (!writing && access != syscall.O_RDONLY) || (writing && (access == syscall.O_RDONLY || flags&syscall.O_APPEND != 0)) {
		return stat, errors.New("snapshot descriptor has invalid access mode")
	}
	return stat, nil
}

func unchangedSnapshot(file *os.File, before syscall.Stat_t) error {
	var current syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &current); err != nil {
		return err
	}
	if current.Dev != before.Dev || current.Ino != before.Ino || current.Mode != before.Mode || current.Uid != before.Uid ||
		current.Size != before.Size || current.Nlink != before.Nlink || current.Mtim != before.Mtim || current.Ctim != before.Ctim {
		return errors.New("published snapshot changed during restore")
	}
	return nil
}

func availableBytes(file *os.File) (uint64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(int(file.Fd()), &fs); err != nil {
		return 0, err
	}
	if fs.Frsize <= 0 || fs.Bavail > math.MaxUint64/uint64(fs.Frsize) {
		return 0, errors.New("invalid repository capacity")
	}
	return fs.Bavail * uint64(fs.Frsize), nil
}

func readEFI(name string) ([]byte, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(efiVariables, &fs); err != nil {
		return nil, fmt.Errorf("open UEFI variable filesystem: %w", err)
	}
	if uint32(fs.Type) != 0xde5e81e4 {
		return nil, errors.New("sysfs EFI variable directory is not efivarfs")
	}
	file, err := os.OpenFile(efiVariables+name+efiGlobal, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const maxVariable = 128 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxVariable+1))
	if err != nil {
		return nil, err
	}
	if len(data) < 4 || len(data) > maxVariable {
		return nil, errors.New("malformed UEFI variable")
	}
	return data[4:], nil
}

func probeNTFS(ctx context.Context, target *os.File) error {
	readOnly, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", target.Fd()))
	if err != nil {
		return fmt.Errorf("reopen pinned C: read-only for NTFS inspection: %w", err)
	}
	defer readOnly.Close()
	return checkNTFSClean(func(tool string, args ...string) ([]byte, error) {
		paths := map[string]string{"ntfs-3g.probe": "/usr/bin/ntfs-3g.probe", "ntfsinfo": "/usr/bin/ntfsinfo", "ntfsls": "/usr/bin/ntfsls"}
		if paths[tool] == "" {
			return nil, errors.New("unsupported NTFS inspection tool")
		}
		return linuxOutput(ctx, paths[tool], readOnly, append(args, "/proc/self/fd/3")...)
	}, func(limit int, args ...string) ([]byte, error) {
		journal := len(args) == 2 && args[0] == "--inode" && args[1] == "2"
		if len(args) == 1 {
			args = []string{"/proc/self/fd/3", args[0]}
		} else {
			args = append(args, "/proc/self/fd/3")
		}
		return linuxPrefix(ctx, readOnly, limit, journal, args...)
	})
}

type commandBuffer struct {
	data  bytes.Buffer
	limit int
}

func (buffer *commandBuffer) Write(data []byte) (int, error) {
	if len(data) > buffer.limit-buffer.data.Len() {
		return 0, errors.New("tool output limit exceeded")
	}
	return buffer.data.Write(data)
}

func linuxCommand(ctx context.Context, path string, file *os.File, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, path, args...)
	command.Env = []string{"LC_ALL=C.UTF-8", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	if file != nil {
		command.ExtraFiles = []*os.File{file}
	}
	return command
}

func linuxOutput(ctx context.Context, path string, file *os.File, args ...string) ([]byte, error) {
	command := linuxCommand(ctx, path, file, args...)
	stdout, stderr := &commandBuffer{limit: 4 << 20}, &commandBuffer{limit: 64 << 10}
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Run(); err != nil || stderr.data.Len() != 0 {
		return nil, fmt.Errorf("%s: %v %.300s", path, err, strings.TrimSpace(stderr.data.String()))
	}
	return stdout.data.Bytes(), ctx.Err()
}

func linuxPrefix(ctx context.Context, file *os.File, limit int, journal bool, args ...string) ([]byte, error) {
	command := linuxCommand(ctx, "/usr/bin/ntfscat", file, args...)
	stderr := &commandBuffer{limit: 64 << 10}
	command.Stderr = stderr
	pipe, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = command.Start(); err != nil {
		pipe.Close()
		return nil, err
	}
	data := make([]byte, limit)
	_, readErr := io.ReadFull(pipe, data)
	readToEOF := readErr == nil && journal && allBytes(data, 0xff)
	if readToEOF {
		readErr = verifyEmptyJournal(pipe, 256<<20-int64(limit))
	}
	if !readToEOF || readErr != nil {
		_ = command.Process.Kill()
	}
	waitErr := command.Wait()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if stderr.data.Len() != 0 || readErr != nil || (readToEOF && waitErr != nil) {
		return nil, fmt.Errorf("cannot read bounded NTFS metadata: read=%v process=%v %.300s", readErr, waitErr, stderr.data.String())
	}
	return data, nil
}

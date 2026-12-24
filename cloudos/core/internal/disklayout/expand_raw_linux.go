package disklayout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func RehearseRawExpansion(ctx context.Context, request RawExpandRequest) (RawExpandResult, error) {
	if err := validateRawExpansion(request); err != nil {
		return RawExpandResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return RawExpandResult{}, err
	}
	return rehearseRawExpansion(ctx, request, runRawNTFSResize)
}

func rehearseRawExpansion(ctx context.Context, request RawExpandRequest, resize func(context.Context, *os.File, uint64, bool) error) (RawExpandResult, error) {
	resolved, err := filepath.EvalSymlinks(request.Source)
	if err != nil || resolved != request.Source {
		return RawExpandResult{}, errors.New("source must be an existing regular image path without symlinks")
	}
	initial, err := os.Lstat(request.Source)
	if err != nil || !initial.Mode().IsRegular() || initial.Size() <= 0 {
		return RawExpandResult{}, errors.New("source is not a nonempty regular image")
	}
	source, err := os.OpenFile(request.Source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return RawExpandResult{}, fmt.Errorf("open source image read-only: %w", err)
	}
	defer source.Close()
	if err := syscall.Flock(int(source.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return RawExpandResult{}, fmt.Errorf("source image is busy: %w", err)
	}
	stat, err := source.Stat()
	if err != nil || !os.SameFile(initial, stat) || !stat.Mode().IsRegular() {
		return RawExpandResult{}, errors.New("source changed while opening image")
	}
	unchanged := func() error {
		current, err := source.Stat()
		if err != nil || stat.Size() != current.Size() || stat.Sys().(*syscall.Stat_t).Mtim != current.Sys().(*syscall.Stat_t).Mtim ||
			stat.Sys().(*syscall.Stat_t).Ctim != current.Sys().(*syscall.Stat_t).Ctim {
			return errors.New("source image changed during rehearsal")
		}
		return nil
	}
	layout, preview, err := inspectRawExpansion(source, uint64(stat.Size()), request)
	if err != nil {
		return RawExpandResult{}, fmt.Errorf("inspect source image: %w", err)
	}
	work, err := createRawExpansionWorkspace(request.Workspace)
	if err != nil {
		return RawExpandResult{}, err
	}
	defer work.Close()
	result := RawExpandResult{Source: request.Source, Output: filepath.Join(request.Workspace, rawExpandedName), Preview: preview, NTFSCheckRecommended: true}
	start := int64(preview.StartLBA * layout.sector)
	oldSize, newSize := int64(preview.CurrentPartitionBytes), int64(preview.ProposedPartitionBytes)
	stageGPT := func(disk, volume *os.File) error {
		if err := disk.Truncate(stat.Size()); err != nil {
			return err
		}
		if err := copySparseExpansionFile(ctx, disk, source, 0, 0, stat.Size()); err != nil {
			return err
		}
		if err := unchanged(); err != nil {
			return err
		}
		copied, copiedPreview, err := inspectRawExpansion(disk, uint64(stat.Size()), request)
		if err != nil || copied != layout || copiedPreview != preview {
			return errors.Join(errors.New("staged image does not match the inspected source"), err)
		}
		if err := volume.Truncate(newSize); err != nil {
			return err
		}
		if err := copySparseExpansionFile(ctx, volume, disk, 0, start, oldSize); err != nil {
			return err
		}
		if err := resize(ctx, volume, uint64(newSize), true); err != nil {
			return fmt.Errorf("NTFS no-action refused to grow the cloned volume: %w", err)
		}
		return writeExpansionGPT(disk, layout, preview.ProposedEndLBA, preview.Identity)
	}
	stageNTFS := func(disk, volume *os.File) error {
		if err := resize(ctx, volume, uint64(newSize), false); err != nil {
			return err
		}
		if state, err := volume.Stat(); err != nil || state.Size() != newSize {
			return errors.New("NTFS resizer changed the staged file size")
		}
		const keepSizeAndPunchHole = 0x01 | 0x02
		if err := syscall.Fallocate(int(disk.Fd()), keepSizeAndPunchHole, start, newSize); err != nil {
			return fmt.Errorf("workspace filesystem must support clearing a sparse image range: %w", err)
		}
		return copySparseExpansionFile(ctx, disk, volume, start, 0, newSize)
	}
	verify := func(disk, _ *os.File) error {
		observed, err := readExpansionGPT(disk, uint64(stat.Size()), layout.sector, preview.Identity)
		expected := layout.partitions
		expected[3].end = preview.ProposedEndLBA
		if err != nil || observed.oldBackup || observed.partitions != expected {
			return errors.Join(errors.New("expanded image failed GPT readback"), err)
		}
		cache := io.NewSectionReader(disk, start, newSize)
		result.ExpandedVolumeBytes, err = verifyRawExpandedNTFS(cache, layout.sector, uint64(newSize), preview.CurrentVolumeBytes, preview.VolumeSerial)
		return err
	}
	if err := runRawExpansionTransaction(ctx, work, &result, stageGPT, stageNTFS, verify); err != nil {
		return RawExpandResult{}, fmt.Errorf("rehearsal workspace %q may contain staged artifacts; do not reuse it: %w", request.Workspace, err)
	}
	return result, nil
}

func copySparseExpansionFile(ctx context.Context, destination, source *os.File, destOffset, sourceOffset, length int64) error {
	const seekData, seekHole = 3, 4
	end := sourceOffset + length
	for position := sourceOffset; position < end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := source.Seek(position, seekData)
		if errors.Is(err, syscall.ENXIO) || err == nil && data >= end {
			return nil
		}
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EOPNOTSUPP) {
			return copyExpansionRange(ctx, destination, source, destOffset, sourceOffset, length, true)
		}
		if err != nil || data < position {
			return errors.Join(errors.New("cannot locate regular image data extent"), err)
		}
		hole, err := source.Seek(data, seekHole)
		if err != nil || hole <= data {
			return errors.Join(errors.New("cannot locate regular image hole boundary"), err)
		}
		if err := copyExpansionRange(ctx, destination, source, destOffset+(data-sourceOffset), data, min(hole, end)-data, true); err != nil {
			return err
		}
		position = hole
	}
	return ctx.Err()
}

func createRawExpansionWorkspace(name string) (*os.Root, error) {
	parentName := filepath.Dir(name)
	if canonical, err := filepath.EvalSymlinks(parentName); err != nil || canonical != parentName {
		return nil, errors.New("workspace parent must be an existing directory without symlinks")
	}
	parentDir, err := os.OpenFile(parentName, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer parentDir.Close()
	parentInfo, err := parentDir.Stat()
	if err != nil {
		return nil, err
	}
	owner := parentInfo.Sys().(*syscall.Stat_t).Uid
	if owner != 0 && owner != uint32(os.Geteuid()) || parentInfo.Mode().Perm()&0022 != 0 && parentInfo.Mode()&os.ModeSticky == 0 {
		return nil, errors.New("workspace parent must be controlled by the current user or root and not writable by others unless sticky")
	}
	parent, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", parentDir.Fd()))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	base := filepath.Base(name)
	if err := parent.Mkdir(base, 0700); err != nil {
		return nil, fmt.Errorf("create a new private rehearsal workspace: %w", err)
	}
	if err := parentDir.Sync(); err != nil {
		return nil, fmt.Errorf("sync new rehearsal workspace: %w", err)
	}
	work, err := parent.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	info, err := work.Stat(".")
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode() != os.ModeDir|0700 {
		work.Close()
		return nil, errors.New("rehearsal workspace is not a private directory")
	}
	return work, nil
}

func runRawNTFSResize(ctx context.Context, volume *os.File, size uint64, dryRun bool) error {
	info, err := volume.Stat()
	if err != nil || !info.Mode().IsRegular() || uint64(info.Size()) != size || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("refusing to pass anything except the private regular staged NTFS file to ntfsresize")
	}
	const tool = "/usr/sbin/ntfsresize"
	if info, err := os.Stat(tool); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("trusted /usr/sbin/ntfsresize is unavailable")
	}
	args := []string{"--no-progress-bar", "--size", strconv.FormatUint(size, 10)}
	if dryRun {
		args = append(args, "--no-action")
	}
	command := exec.CommandContext(ctx, tool, append(args, "/proc/self/fd/3")...)
	command.ExtraFiles = []*os.File{volume}
	command.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	if !dryRun {
		command.Stdin = strings.NewReader("y\n")
	}
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ntfsresize: %w: %.4096s", err, output)
	}
	return nil
}

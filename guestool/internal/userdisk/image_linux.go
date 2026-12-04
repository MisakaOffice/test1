package userdisk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func buildImage(ctx context.Context, dir *os.File, entry record, fixture bool) (_ *stagedFile, retErr error) {
	formatter, err := exec.LookPath("mkntfs")
	if err != nil {
		return nil, err
	}
	converter, err := exec.LookPath("qemu-img")
	if err != nil {
		return nil, err
	}
	copyTool, err := exec.LookPath("ntfscp")
	if err != nil {
		return nil, err
	}
	readTool, err := exec.LookPath("ntfscat")
	if err != nil {
		return nil, err
	}
	raw, err := stage(dir, ".raw")
	if err != nil {
		return nil, err
	}
	var image *stagedFile
	defer func() {
		retErr = errors.Join(retErr, raw.cleanup())
		if retErr != nil && image != nil {
			retErr = errors.Join(retErr, image.cleanup())
		}
	}()
	if err := raw.Truncate(entry.CapacityBytes); err != nil {
		return nil, err
	}
	if err := formatPartition(ctx, dir, raw.File, formatter, copyTool, readTool, entry, fixture); err != nil {
		return nil, err
	}
	_, diskID, partID := recordGUIDs(entry)
	if err := writeGPT(raw, entry.CapacityBytes, diskID, partID); err != nil {
		return nil, err
	}
	if err := raw.Sync(); err != nil {
		return nil, err
	}
	image, err = stage(dir, ".vhdx")
	if err != nil {
		return nil, err
	}
	if !fixture {
		for _, file := range []*os.File{raw.File, image.File} {
			if err := requireNTFSAttributes(file); err != nil {
				return nil, err
			}
		}
		if err := ProtectNTFSHostFile(image.File); err != nil {
			return nil, err
		}
	}
	files := []*os.File{raw.File, image.File}
	options := fmt.Sprintf("subformat=dynamic,block_size=%d,log_size=%d,block_state_zero=off", blockBytes, mib)
	if err := runImageTool(ctx, converter, files, "convert", "-f", "raw", "-O", "vhdx", "-o", options, "--", "/proc/self/fd/3", "/proc/self/fd/4"); err != nil {
		return nil, err
	}
	if err := setImageID(image.File, entry); err != nil {
		return nil, err
	}
	if err := runImageTool(ctx, converter, files, "compare", "-f", "raw", "-F", "vhdx", "--", "/proc/self/fd/3", "/proc/self/fd/4"); err != nil {
		return nil, err
	}
	return image, nil
}

func formatPartition(ctx context.Context, dir, raw *os.File, formatter, copyTool, readTool string, entry record, fixture bool) (retErr error) {
	volume, err := stage(dir, ".ntfs.raw")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, volume.cleanup()) }()
	if !fixture {
		if err := requireNTFSAttributes(volume.File); err != nil {
			return err
		}
	}
	sectors := partitionSectors(entry.CapacityBytes)
	size := sectors * sectorBytes
	if err := volume.Truncate(size); err != nil {
		return err
	}
	if err := runImageTool(ctx, formatter, []*os.File{volume.File}, "-F", "-Q", "-L", "CloudOSData", "-s", "512", "-c", "4096",
		"-p", strconv.Itoa(partitionStartLBA), "-H", "255", "-S", "63", "/proc/self/fd/3", strconv.FormatInt(sectors, 10)); err != nil {
		return err
	}
	if err := restrictVolume(ctx, copyTool, readTool, volume, entry.WindowsSID); err != nil {
		return err
	}
	if err := verifyNTFS(volume, 0, sectors); err != nil {
		return err
	}
	return copyPartition(ctx, raw, volume, size)
}

func copyPartition(ctx context.Context, target io.WriterAt, source io.ReaderAt, size int64) error {
	const chunk = 4 * mib
	buffer := make([]byte, chunk)
	zeros := make([]byte, 4096)
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		data := buffer[:min(chunk, size-offset)]
		if _, err := source.ReadAt(data, offset); err != nil {
			return err
		}
		for index := 0; index < len(data); index += len(zeros) {
			part := data[index:min(index+len(zeros), len(data))]
			if !allZero(part, zeros) {
				if _, err := target.WriteAt(part, offset+partitionStartLBA*sectorBytes+int64(index)); err != nil {
					return err
				}
			}
		}
		offset += int64(len(data))
	}
	return nil
}

func runImageTool(ctx context.Context, tool string, files []*os.File, arguments ...string) error {
	_, err := imageTool(ctx, tool, files, arguments...)
	return err
}

func imageTool(ctx context.Context, tool string, files []*os.File, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, tool, arguments...)
	command.ExtraFiles = files
	command.Env = append(os.Environ(), "LC_ALL=C")
	output, err := command.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			output = append(output, exitError.Stderr...)
		}
		return nil, fmt.Errorf("%s: %w: %s", tool, err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

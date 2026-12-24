//go:build linux

package datadisk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/userdisk"
)

func dataDirPath(dir *os.File) string { return fmt.Sprintf("/proc/self/fd/%d", dir.Fd()) }

func protectDataImage(dir *os.File, path string) error {
	var volume syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &volume); err != nil {
		return err
	}
	if volume.Type == 0x7366746e || volume.Type == 0x65735546 {
		file, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		if err := errors.Join(userdisk.ProtectNTFSHostFile(file), file.Sync(), file.Close()); err != nil {
			return err
		}
	}
	return dir.Sync()
}

func createLinuxExt4DataImage(ctx context.Context, path string, capacityBytes int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	err = f.Truncate(capacityBytes)
	if mkfs, lookErr := exec.LookPath("mkfs.ext4"); err == nil && lookErr == nil {
		cmd := exec.CommandContext(ctx, mkfs, "-F", "-q", "-O", "^has_journal,extents", "-m", "1", "-L", "CLOUDOS-DATA", "/proc/self/fd/3")
		cmd.ExtraFiles = []*os.File{f}
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			err = fmt.Errorf("mkfs.ext4 personal data disk: %w: %s", runErr, strings.TrimSpace(string(out)))
		}
	}
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

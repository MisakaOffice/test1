//go:build !linux

package datadisk

import (
	"context"
	"encoding/binary"
	"os"
)

func dataDirPath(dir *os.File) string { return dir.Name() }

func protectDataImage(*os.File, string) error { return nil }

func createLinuxExt4DataImage(ctx context.Context, path string, capacityBytes int64) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if result != nil {
			_ = os.Remove(path)
		}
	}()
	if err := f.Truncate(capacityBytes); err != nil {
		f.Close()
		return err
	}
	// Write a minimal valid clean ext4 superblock magic (0xEF53 at offset 1024+56, clean state=1 at 1024+58) for cross-platform validation.
	var sb [1024]byte
	binary.LittleEndian.PutUint16(sb[56:58], 0xef53)
	binary.LittleEndian.PutUint16(sb[58:60], 1)
	if _, err := f.WriteAt(sb[:], 1024); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

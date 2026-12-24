package oscapture

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type Inventory struct {
	Systems []System `json:"systems"`
	Targets []Target `json:"targets"`
}

type System struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Version    string `json:"version,omitempty"`
	Label      string `json:"label"`
	Device     string `json:"device"`
	Disk       string `json:"disk"`
	Filesystem string `json:"filesystem"`
	SizeBytes  int64  `json:"sizeBytes"`
	CanExport  bool   `json:"canExport"`
	Reason     string `json:"reason,omitempty"`
	diskNumber string
}

type Target struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Device     string `json:"device"`
	Disk       string `json:"disk"`
	Filesystem string `json:"filesystem"`
	SizeBytes  int64  `json:"sizeBytes"`
	CanExport  bool   `json:"canExport"`
	Reason     string `json:"reason,omitempty"`
	diskNumber string
}

type Progress struct {
	Event string `json:"event"`
	Phase string `json:"phase"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

type Result struct {
	Event        string               `json:"event"`
	Name         string               `json:"name"`
	SourceID     string               `json:"sourceId"`
	TargetID     string               `json:"targetId"`
	Kind         string               `json:"kind"`
	BootVerified bool                 `json:"bootVerified"`
	Manifest     imagebundle.Manifest `json:"manifest"`
}

type Request struct {
	SourceID, TargetID, Name string
	Progress                 func(Progress)
}

const (
	fixedBlock = 2 * mib
	imageExt   = ".cloudos.qcow2"
)

var (
	baseName           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	dosName            = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(?:\.|$)`)
	errUnsupportedHost = errors.New("offline capture requires the CloudOS Linux live environment")
)

func exportName(name string) (string, error) {
	stem := strings.TrimSuffix(name, imageExt)
	if !baseName.MatchString(stem) || strings.HasSuffix(stem, ".") || dosName.MatchString(stem) {
		return "", errors.New("output name must be a simple ASCII file name, not a path")
	}
	return stem + imageExt, nil
}

func virtualSize(volume int64) (int64, error) {
	if volume < mib || volume > imagebundle.MaxMemberSize || volume%sector512 != 0 {
		return 0, errors.New("unsupported NTFS volume size or alignment")
	}
	size := (volume + dataStart*sector512 + entryArea + sector512 + fixedBlock - 1) &^ (fixedBlock - 1)
	if size+16*mib > imagebundle.MaxMemberSize {
		return 0, errors.New("normalized VHDX would exceed the portable member limit; capture does not shrink the NTFS volume")
	}
	return size, nil
}

func checkSelection(source System, target Target) (int64, error) {
	if source.Kind != "windows" || !source.CanExport {
		return 0, fmt.Errorf("only an eligible offline Windows installation can be exported: %s", source.Reason)
	}
	if source.diskNumber == "" || target.diskNumber == "" {
		return 0, errors.New("cannot verify the physical source and target disks")
	}
	if source.diskNumber == target.diskNumber {
		return 0, errors.New("source and destination are on the same physical disk")
	}
	if target.Filesystem == "vfat" {
		return 0, errors.New("FAT32 cannot hold the capture workspace; use NTFS, exFAT, or ext4")
	}
	if !target.CanExport {
		return 0, fmt.Errorf("target unavailable: %s", target.Reason)
	}
	if target.Filesystem != "ntfs" && target.Filesystem != "ext4" && target.Filesystem != "exfat" {
		return 0, errors.New("unsupported capture destination filesystem")
	}
	size, err := virtualSize(source.SizeBytes)
	if err != nil {
		return 0, err
	}
	peak := 3*size + 128*mib
	if target.SizeBytes < peak {
		return 0, fmt.Errorf("insufficient target space: need at least %d bytes for raw, fixed VHDX and verified bundle", peak)
	}
	return peak, nil
}

func ntfsBootPair(source io.ReaderAt, volumeBytes int64) ([sector512]byte, error) {
	var boot, backup [sector512]byte
	if _, err := virtualSize(volumeBytes); err != nil {
		return boot, err
	}
	if err := readExact(source, boot[:], 0); err != nil {
		return boot, err
	}
	if string(boot[3:11]) == "-FVE-FS-" {
		return boot, errors.New("BitLocker is not supported; decrypt the volume in Windows first")
	}
	cluster := boot[13]
	sectors := le.Uint64(boot[40:])
	if string(boot[3:11]) != "NTFS    " || le.Uint16(boot[11:]) != sector512 || le.Uint16(boot[510:]) != 0xaa55 ||
		cluster == 0 || cluster > 128 || cluster&(cluster-1) != 0 || sectors != uint64(volumeBytes/sector512-1) ||
		le.Uint64(boot[48:]) == 0 || le.Uint64(boot[48:]) >= sectors/uint64(cluster) ||
		le.Uint64(boot[56:]) == 0 || le.Uint64(boot[56:]) >= sectors/uint64(cluster) || le.Uint64(boot[72:]) == 0 || le.Uint32(boot[80:]) != 0 {
		return boot, errors.New("unsupported NTFS boot sector or partition boundary")
	}
	if err := readExact(source, backup[:], volumeBytes-sector512); err != nil {
		return boot, err
	}
	if backup != boot {
		return boot, errors.New("primary and backup NTFS boot sectors differ")
	}
	return boot, nil
}

func stageRaw(ctx context.Context, path string, source io.ReaderAt, volumeBytes int64, progress func(Progress)) (retErr error) {
	boot, err := ntfsBootPair(source, volumeBytes)
	if err != nil {
		return err
	}
	diskBytes, _ := virtualSize(volumeBytes)
	if err := ctx.Err(); err != nil {
		return err
	}
	disk, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, disk.Close())
		if retErr != nil {
			retErr = errors.Join(retErr, os.Remove(path))
		}
	}()
	if err := disk.Truncate(diskBytes); err != nil {
		return err
	}
	if err := writeNormalizedGPT(disk, diskBytes, volumeBytes); err != nil {
		return err
	}
	report(progress, "capture", 0, volumeBytes)
	buffer := make([]byte, 4*mib)
	digest := sha256.New()
	for offset := int64(0); offset < volumeBytes; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buffer[:min(int64(len(buffer)), volumeBytes-offset)]
		if err := readExact(source, chunk, offset); err != nil {
			return err
		}
		for _, location := range []int64{0, volumeBytes - sector512} {
			if relative := location - offset; relative >= 0 && relative < int64(len(chunk)) {
				if !bytes.Equal(chunk[relative:relative+sector512], boot[:]) {
					return errors.New("source boot sector changed during capture")
				}
				le.PutUint32(chunk[relative+28:], dataStart)
			}
		}
		_, _ = digest.Write(chunk)
		if err := writeAt(disk, chunk, dataStart*sector512+offset); err != nil {
			return err
		}
		offset += int64(len(chunk))
		report(progress, "capture", offset, volumeBytes)
	}
	if err := disk.Sync(); err != nil {
		return err
	}
	if _, err := readGPT(disk, diskBytes, sector512); err != nil {
		return fmt.Errorf("staged GPT readback: %w", err)
	}
	report(progress, "capture-verify", 0, volumeBytes)
	readback := sha256.New()
	for offset := int64(0); offset < volumeBytes; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buffer[:min(int64(len(buffer)), volumeBytes-offset)]
		if err := readExact(disk, chunk, dataStart*sector512+offset); err != nil {
			return err
		}
		_, _ = readback.Write(chunk)
		offset += int64(len(chunk))
		report(progress, "capture-verify", offset, volumeBytes)
	}
	if !bytes.Equal(digest.Sum(nil), readback.Sum(nil)) {
		return errors.New("staged Windows volume does not match captured bytes")
	}
	return ctx.Err()
}

func report(callback func(Progress), phase string, done, total int64) {
	if callback != nil {
		callback(Progress{Event: "progress", Phase: phase, Done: done, Total: total})
	}
}

func buildBundle(ctx context.Context, destination string, source io.ReaderAt, volumeBytes int64, qemu string, progress func(Progress)) (manifest imagebundle.Manifest, retErr error) {
	if err := ctx.Err(); err != nil {
		return manifest, err
	}
	if _, err := os.Lstat(destination); err == nil {
		return manifest, &os.PathError{Op: "create", Path: destination, Err: os.ErrExist}
	} else if !errors.Is(err, os.ErrNotExist) {
		return manifest, err
	}
	work, err := os.MkdirTemp(filepath.Dir(destination), ".capture-")
	if err != nil {
		return manifest, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(work)) }()
	raw, fixed := filepath.Join(work, "disk.raw"), filepath.Join(work, imagebundle.V0Filename)
	if err := stageRaw(ctx, raw, source, volumeBytes, progress); err != nil {
		return manifest, err
	}
	report(progress, "vhdx", 0, 1)
	if err := convertFixed(ctx, qemu, raw, fixed); err != nil {
		return manifest, err
	}
	if err := os.Remove(raw); err != nil {
		return manifest, err
	}
	report(progress, "vhdx", 1, 1)
	id, err := vhdx.NewGUID()
	if err != nil {
		return manifest, err
	}
	return imagebundle.Export(ctx, destination, imagebundle.ExportRequest{
		SystemID: "win-" + id.String(), DefaultSlot: imagebundle.SlotV0, V0: imagebundle.Source{Path: fixed},
		Options: imagebundle.Options{QEMUImg: qemu, Progress: func(stage imagebundle.Stage, done, total int64) {
			report(progress, "bundle-"+string(stage), done, total)
		}},
	})
}

// convertFixed converts the staged raw GPT image into the standalone V0 VHDX.
// The output is a dynamic (sparse) 2 MiB-block image: all-zero blocks stay
// NotPresent and read as zero, so the file only carries the volume's data.
func convertFixed(ctx context.Context, qemu, raw, fixed string) error {
	if err := runTool(ctx, qemu, "convert", "-f", "raw", "-O", "vhdx", "-o", "subformat=dynamic,block_size=2097152,block_state_zero=off", raw, fixed); err != nil {
		return err
	}
	info, err := vhdx.Inspect(fixed)
	if err != nil {
		return err
	}
	rawInfo, err := os.Stat(raw)
	if err != nil {
		return err
	}
	if info.HasParent || info.Parent != nil || info.HasPendingLog() || info.LogicalSectorSize != sector512 || info.VirtualDiskSize != uint64(rawInfo.Size()) {
		return errors.New("conversion did not produce the required standalone 512-byte-sector VHDX")
	}
	return runTool(ctx, qemu, "compare", "-f", "raw", "-F", "vhdx", raw, fixed)
}

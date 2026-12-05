package disklayout

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path"
)

const rawExpandedName = "expanded.raw"
const rawStagedDiskName = ".staged-disk.raw"
const rawStagedVolumeName = ".staged-wincache.ntfs"

type RawExpandRequest struct {
	Source      string
	Workspace   string
	SectorBytes uint64
	AddGiB      uint64
	UseAll      bool
}

type RawExpandResult struct {
	Source               string        `json:"source"`
	Output               string        `json:"output"`
	Preview              ExpandPreview `json:"preview"`
	ExpandedVolumeBytes  uint64        `json:"expandedVolumeBytes"`
	NTFSCheckRecommended bool          `json:"ntfsCheckRecommended"`
}

func validRawExpansionPath(name string) bool {
	return cleanAbsolutePath(name) && name != "/" && !mountOverlaps(name, "/dev") && !mountOverlaps(name, "/proc") && !mountOverlaps(name, "/sys")
}

func validateRawExpansion(request RawExpandRequest) error {
	if !validRawExpansionPath(request.Source) || !validRawExpansionPath(request.Workspace) ||
		(request.Source == request.Workspace) || (path.Ext(request.Source) != ".raw" && path.Ext(request.Source) != ".img") {
		return errors.New("rehearsal requires an absolute regular .raw or .img source and a separate new workspace outside device and kernel paths")
	}
	if !validSectorSize(request.SectorBytes) || request.UseAll == (request.AddGiB != 0) || request.AddGiB > math.MaxUint64/gib {
		return errors.New("specify a 512- or 4096-byte sector and exactly one of --use-all or positive --add-gib in range")
	}
	return nil
}

func readRawExpansionIdentity(reader io.ReaderAt, sector uint64) (Identity, error) {
	header, err := expansionGPTHeader(reader, 1, sector)
	if err != nil {
		return Identity{}, err
	}
	entries, err := expansionRead(reader, 2*sector, gptEntryBytes)
	if err != nil {
		return Identity{}, err
	}
	return Identity{
		DiskGUID: expansionFormatGUID(header[56:72]), ESPPARTUUID: expansionFormatGUID(entries[16:32]),
		CloudPARTUUID: expansionFormatGUID(entries[2*128+16 : 2*128+32]), CachePARTUUID: expansionFormatGUID(entries[3*128+16 : 3*128+32]),
	}, nil
}

func expansionFormatGUID(raw []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(raw), binary.LittleEndian.Uint16(raw[4:]), binary.LittleEndian.Uint16(raw[6:]), raw[8:10], raw[10:16])
}

type rawExpansionImage interface {
	io.ReaderAt
	io.WriterAt
}

func writeExpansionGPT(image rawExpansionImage, layout expansionGPT, end uint64, identity Identity) error {
	if end <= layout.partitions[3].end || end > layout.lastUsable {
		return errors.New("invalid P4 growth boundary")
	}
	sector := layout.sector
	last := layout.capacity/sector - 1
	backupTable := last - gptEntryBytes/sector
	entries, err := expansionRead(image, 2*sector, gptEntryBytes)
	if err != nil {
		return err
	}
	mbr, err := expansionRead(image, 0, sector)
	if err != nil {
		return err
	}
	binary.LittleEndian.PutUint64(entries[3*128+40:], end)
	binary.LittleEndian.PutUint32(mbr[458:], uint32(min(last, math.MaxUint32)))
	checksum := crc32.ChecksumIEEE(entries)
	for _, piece := range []struct {
		lba  uint64
		data []byte
	}{
		{backupTable, entries},
		{last, gptHeader(sector, last, 1, backupTable, layout.lastUsable, identity.DiskGUID, checksum)},
		{2, entries},
		{1, gptHeader(sector, 1, last, 2, layout.lastUsable, identity.DiskGUID, checksum)},
		{0, mbr},
	} {
		if err := expansionWriteAt(image, piece.data, int64(piece.lba*sector)); err != nil {
			return fmt.Errorf("write copied GPT at LBA %d: %w", piece.lba, err)
		}
	}
	if layout.oldBackup {
		for _, piece := range []struct{ lba, bytes uint64 }{{layout.backupLBA - gptEntryBytes/sector, gptEntryBytes}, {layout.backupLBA, sector}} {
			if err := expansionWriteAt(image, make([]byte, piece.bytes), int64(piece.lba*sector)); err != nil {
				return fmt.Errorf("clear obsolete backup GPT: %w", err)
			}
		}
	}
	return nil
}

func expansionWriteAt(writer io.WriterAt, data []byte, offset int64) error {
	if count, err := writer.WriteAt(data, offset); err != nil || count != len(data) {
		return errors.Join(io.ErrShortWrite, err)
	}
	return nil
}

func copyExpansionRange(ctx context.Context, destination io.WriterAt, source io.ReaderAt, destOffset, sourceOffset, size int64, skipZero bool) error {
	buffer := make([]byte, 4<<20)
	zeros := make([]byte, len(buffer))
	for copied := int64(0); copied < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buffer[:min(size-copied, int64(len(buffer)))]
		if count, err := source.ReadAt(chunk, sourceOffset+copied); count != len(chunk) || err != nil {
			return errors.Join(io.ErrUnexpectedEOF, err)
		}
		if !skipZero || !bytes.Equal(chunk, zeros[:len(chunk)]) {
			if err := expansionWriteAt(destination, chunk, destOffset+copied); err != nil {
				return err
			}
		}
		copied += int64(len(chunk))
	}
	return ctx.Err()
}

func runRawExpansionTransaction(ctx context.Context, work *os.Root, result *RawExpandResult, stageGPT, stageNTFS, verify func(*os.File, *os.File) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := work.Lstat(rawExpandedName); !errors.Is(err, os.ErrNotExist) {
		return errors.New("rehearsal output already exists or cannot be checked")
	}
	directory, err := work.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	record := func(name string) error {
		file, err := work.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := errors.Join(json.NewEncoder(file).Encode(result), file.Sync(), file.Close()); err != nil {
			return err
		}
		return directory.Sync()
	}
	if err := record("00-intent.json"); err != nil {
		return fmt.Errorf("persist raw expansion intent: %w", err)
	}
	disk, err := work.OpenFile(rawStagedDiskName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer disk.Close()
	volume, err := work.OpenFile(rawStagedVolumeName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer volume.Close()
	for _, phase := range []struct {
		marker string
		run    func(*os.File, *os.File) error
	}{{"10-gpt.json", stageGPT}, {"20-ntfs.json", stageNTFS}, {"30-verified.json", verify}} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := phase.run(disk, volume); err != nil {
			return fmt.Errorf("before %s: %w", phase.marker, err)
		}
		if err := errors.Join(disk.Sync(), volume.Sync()); err != nil {
			return err
		}
		if err := record(phase.marker); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := work.Link(rawStagedDiskName, rawExpandedName); err != nil {
		return fmt.Errorf("publish verified image without overwriting: %w", err)
	}
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("verified output is visible but its publication could not be synced: %w", err)
	}
	_ = work.Remove(rawStagedVolumeName)
	_ = work.Remove(rawStagedDiskName)
	return nil
}

func verifyRawExpandedNTFS(volume io.ReaderAt, sector, partitionBytes, oldVolumeBytes uint64, serial string) (uint64, error) {
	boot, err := expansionRead(volume, 0, sector)
	if err != nil {
		return 0, err
	}
	end, observed, valid := expansionNTFSBoot(boot, sector)
	if !valid || fmt.Sprintf("%016x", observed) != serial || end >= partitionBytes/sector {
		return 0, errors.New("resized NTFS has incorrect serial or bounds")
	}
	clusterSectors := uint64(boot[13])
	if clusterSectors > 128 {
		if clusterSectors < 244 {
			return 0, errors.New("unsupported NTFS cluster size")
		}
		clusterSectors = 1 << (256 - clusterSectors)
	}
	if clusterSectors == 0 || clusterSectors&(clusterSectors-1) != 0 || end != (partitionBytes/sector-1)/clusterSectors*clusterSectors || (end+1)*sector <= oldVolumeBytes {
		return 0, errors.New("NTFS did not grow to the expected cluster boundary")
	}
	backup, err := expansionRead(volume, partitionBytes-sector, sector)
	if err != nil || !matchingExpansionNTFSBoot(boot, backup, sector) {
		return 0, errors.Join(errors.New("resized NTFS backup record disagrees at the partition end"), err)
	}
	return (end + 1) * sector, nil
}

func inspectRawExpansion(source io.ReaderAt, size uint64, request RawExpandRequest) (expansionGPT, ExpandPreview, error) {
	identity, err := readRawExpansionIdentity(source, request.SectorBytes)
	if err != nil {
		return expansionGPT{}, ExpandPreview{}, err
	}
	layout, err := readExpansionGPT(source, size, request.SectorBytes, identity)
	if err != nil {
		return expansionGPT{}, ExpandPreview{}, err
	}
	preview, err := planExpansion(layout, ExpandRequest{AddGiB: request.AddGiB, UseAll: request.UseAll})
	if err != nil {
		return expansionGPT{}, ExpandPreview{}, err
	}
	if preview.ProposedEndLBA <= preview.CurrentEndLBA {
		return expansionGPT{}, ExpandPreview{}, errors.New("raw image has no adjacent space for P4 growth")
	}
	cache := io.NewSectionReader(source, int64(preview.StartLBA*layout.sector), int64(preview.CurrentPartitionBytes))
	preview.VolumeSerial, preview.CurrentVolumeBytes, err = readExpansionNTFS(cache, layout.sector, preview.CurrentPartitionBytes)
	preview.Identity = identity
	return layout, preview, err
}

package oscapture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	mib       = 1 << 20
	sector512 = 512
	msrType   = "e3c9e316-0b5c-4db8-817d-f92df00215ae"
	basicType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
	espType   = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	msrStart  = mib / sector512
	msrCount  = 16 * mib / sector512
	dataStart = msrStart + msrCount
	entrySize = 128
	entryArea = 128 * entrySize
)

var le = binary.LittleEndian

type partition struct {
	number       uint32
	first, count uint64
	id, kind     vhdx.GUID
	attributes   uint64
}

type gpt struct {
	id    vhdx.GUID
	parts []partition
}

func readExact(reader io.ReaderAt, data []byte, offset int64) error {
	count, err := reader.ReadAt(data, offset)
	if count != len(data) && err == nil {
		return io.ErrUnexpectedEOF
	}
	return err
}

func allByte(data []byte, value byte) bool {
	for _, item := range data {
		if item != value {
			return false
		}
	}
	return true
}

func readGPT(reader io.ReaderAt, size, sector int64) (gpt, error) {
	if (sector != sector512 && sector != 4096) || size < mib || size%sector != 0 {
		return gpt{}, errors.New("invalid GPT disk or sector size")
	}
	lastLBA := uint64(size/sector - 1)
	var mbr [512]byte
	if err := readExact(reader, mbr[:], 0); err != nil {
		return gpt{}, err
	}
	if le.Uint16(mbr[510:]) != 0xaa55 || mbr[446] != 0 || mbr[450] != 0xee || le.Uint32(mbr[454:]) != 1 ||
		le.Uint32(mbr[458:]) != uint32(min(lastLBA, math.MaxUint32)) || !allByte(mbr[462:510], 0) {
		return gpt{}, errors.New("source does not have a protective GPT MBR (hybrid/legacy layouts are unsupported)")
	}
	type table struct {
		id          vhdx.GUID
		first, last uint64
		entries     []byte
	}
	read := func(current, other uint64) (table, error) {
		invalid := fmt.Errorf("invalid GPT header or partition table at LBA %d", current)
		header := make([]byte, sector)
		if err := readExact(reader, header, int64(current)*sector); err != nil {
			return table{}, err
		}
		checksum := le.Uint32(header[16:])
		clear(header[16:20])
		if string(header[:8]) != "EFI PART" || le.Uint32(header[8:]) != 0x10000 || le.Uint32(header[12:]) != 92 || le.Uint32(header[20:]) != 0 ||
			le.Uint64(header[24:]) != current || le.Uint64(header[32:]) != other || crc32.ChecksumIEEE(header[:92]) != checksum {
			return table{}, invalid
		}
		first, last, start := le.Uint64(header[40:]), le.Uint64(header[48:]), le.Uint64(header[72:])
		count := uint64(le.Uint32(header[80:]))
		if count < 128 || count > 1024 || le.Uint32(header[84:]) != entrySize || first < 2 || first > last || last >= lastLBA {
			return table{}, invalid
		}
		span := (count*entrySize + uint64(sector) - 1) / uint64(sector)
		if current == 1 && (start < 2 || start >= first || span > first-start) ||
			current != 1 && (start <= last || start >= current || span > current-start) {
			return table{}, invalid
		}
		id, data := vhdx.GUID(header[56:72]), make([]byte, count*entrySize)
		if err := readExact(reader, data, int64(start)*sector); err != nil {
			return table{}, err
		}
		if id.IsZero() || crc32.ChecksumIEEE(data) != le.Uint32(header[88:]) {
			return table{}, invalid
		}
		return table{id, first, last, data}, nil
	}
	primary, err := read(1, lastLBA)
	if err != nil {
		return gpt{}, err
	}
	backup, err := read(lastLBA, 1)
	if err != nil {
		return gpt{}, err
	}
	if primary.id != backup.id || primary.first != backup.first || primary.last != backup.last || !bytes.Equal(primary.entries, backup.entries) {
		return gpt{}, errors.New("primary and backup GPT disagree")
	}
	result := gpt{id: primary.id}
	seen := map[vhdx.GUID]bool{primary.id: true}
	for offset := 0; offset < len(primary.entries); offset += entrySize {
		entry := primary.entries[offset : offset+entrySize]
		kind, id := vhdx.GUID(entry[:16]), vhdx.GUID(entry[16:32])
		if kind.IsZero() {
			if !allByte(entry, 0) {
				return gpt{}, errors.New("unused GPT entry contains data")
			}
			continue
		}
		first, last := le.Uint64(entry[32:]), le.Uint64(entry[40:])
		if id.IsZero() || seen[id] || first < primary.first || first > last || last > primary.last {
			return gpt{}, errors.New("invalid GPT partition boundaries or identity")
		}
		seen[id] = true
		result.parts = append(result.parts, partition{uint32(offset/entrySize + 1), first, last - first + 1, id, kind, le.Uint64(entry[48:])})
	}
	sorted := slices.Clone(result.parts)
	slices.SortFunc(sorted, func(left, right partition) int {
		if left.first < right.first {
			return -1
		}
		if left.first > right.first {
			return 1
		}
		return 0
	})
	for index := 1; index < len(sorted); index++ {
		if sorted[index-1].first+sorted[index-1].count > sorted[index].first {
			return gpt{}, errors.New("overlapping GPT partitions")
		}
	}
	return result, nil
}

func requireMatchingPartition(table gpt, number uint32, id string, start, length int64) error {
	for _, part := range table.parts {
		if part.number == number && strings.EqualFold(part.id.String(), id) && strings.EqualFold(part.kind.String(), basicType) && part.attributes == 0 &&
			int64(part.first)*sector512 == start && int64(part.count)*sector512 == length {
			return nil
		}
	}
	return errors.New("Windows needs a single GPT basic-data volume whose identity and boundaries match the kernel")
}

func writeAt(output io.WriterAt, data []byte, offset int64) error {
	count, err := output.WriteAt(data, offset)
	if count != len(data) && err == nil {
		return io.ErrShortWrite
	}
	return err
}

func writeNormalizedGPT(output io.WriterAt, diskBytes, volumeBytes int64) error {
	lastLBA := uint64(diskBytes/sector512 - 1)
	backupLBA := lastLBA - entryArea/sector512
	diskID, err := vhdx.NewGUID()
	if err != nil {
		return err
	}
	entries := make([]byte, entryArea)
	for index, start := range []uint64{msrStart, dataStart} {
		id, err := vhdx.NewGUID()
		if err != nil {
			return err
		}
		kind, _ := vhdx.ParseGUID([]string{msrType, basicType}[index])
		entry := entries[index*entrySize:]
		copy(entry[:16], kind[:])
		copy(entry[16:32], id[:])
		le.PutUint64(entry[32:], start)
		le.PutUint64(entry[40:], []uint64{dataStart - 1, start + uint64(volumeBytes/sector512) - 1}[index])
	}
	mbr := make([]byte, sector512)
	copy(mbr[446:], []byte{0, 0, 2, 0, 0xee, 0xff, 0xff, 0xff})
	le.PutUint32(mbr[454:], 1)
	le.PutUint32(mbr[458:], uint32(min(lastLBA, math.MaxUint32)))
	le.PutUint16(mbr[510:], 0xaa55)
	if err := writeAt(output, mbr, 0); err != nil {
		return err
	}
	for _, side := range []struct{ current, other, entriesAt uint64 }{{1, lastLBA, 2}, {lastLBA, 1, backupLBA}} {
		header := make([]byte, sector512)
		copy(header, "EFI PART")
		le.PutUint32(header[8:], 0x10000)
		le.PutUint32(header[12:], 92)
		le.PutUint64(header[24:], side.current)
		le.PutUint64(header[32:], side.other)
		le.PutUint64(header[40:], 2+entryArea/sector512)
		le.PutUint64(header[48:], backupLBA-1)
		copy(header[56:], diskID[:])
		le.PutUint64(header[72:], side.entriesAt)
		le.PutUint32(header[80:], entryArea/entrySize)
		le.PutUint32(header[84:], entrySize)
		le.PutUint32(header[88:], crc32.ChecksumIEEE(entries))
		le.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		if err := writeAt(output, entries, int64(side.entriesAt)*sector512); err != nil {
			return err
		}
		if err := writeAt(output, header, int64(side.current)*sector512); err != nil {
			return err
		}
	}
	return nil
}

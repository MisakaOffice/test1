package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	espType   = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	msrType   = "e3c9e316-0b5c-4db8-817d-f92df00215ae"
	linuxType = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	basicType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
)

type partition struct {
	number       uint32
	first, count uint64
	id, kind     vhdx.GUID
}

type gpt struct {
	id    vhdx.GUID
	parts []partition
}

func readAt(reader io.ReaderAt, output []byte, offset uint64) error {
	count, err := reader.ReadAt(output, int64(offset))
	if err == nil && count != len(output) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func readGPT(reader io.ReaderAt, size, sector uint64) (gpt, error) {
	if (sector != 512 && sector != 4096) || size > math.MaxInt64 || size%sector != 0 || size < mib {
		return gpt{}, errors.New("invalid GPT disk or sector size")
	}
	lastLBA := size/sector - 1
	var mbr [512]byte
	if err := readAt(reader, mbr[:], 0); err != nil {
		return gpt{}, err
	}
	entry := mbr[446:462]
	protectiveSize := le.Uint32(entry[12:])
	if le.Uint16(mbr[510:]) != 0xaa55 || entry[0] != 0 || entry[4] != 0xee || le.Uint32(entry[8:]) != 1 ||
		(protectiveSize != math.MaxUint32 && uint64(protectiveSize) != lastLBA) || !allBytes(mbr[462:510], 0) {
		return gpt{}, errors.New("invalid or hybrid GPT protective MBR")
	}
	type table struct {
		id          vhdx.GUID
		first, last uint64
		data        []byte
	}
	readTable := func(current, other uint64) (table, error) {
		invalid := fmt.Errorf("invalid GPT header/table at LBA %d", current)
		header := make([]byte, sector)
		if err := readAt(reader, header, current*sector); err != nil {
			return table{}, err
		}
		length, checksum := le.Uint32(header[12:]), le.Uint32(header[16:])
		clear(header[16:20])
		if string(header[:8]) != "EFI PART" || le.Uint32(header[8:]) != 0x10000 || length != 92 || le.Uint32(header[20:]) != 0 ||
			le.Uint64(header[24:]) != current || le.Uint64(header[32:]) != other || crc32.ChecksumIEEE(header[:length]) != checksum {
			return table{}, invalid
		}
		first, last, entries := le.Uint64(header[40:]), le.Uint64(header[48:]), le.Uint64(header[72:])
		count, entrySize := uint64(le.Uint32(header[80:])), uint64(le.Uint32(header[84:]))
		if count < 128 || count > 1024 || entrySize != 128 || first < 2 || first > last || last >= lastLBA {
			return table{}, invalid
		}
		span := (count*entrySize + sector - 1) / sector
		if current == 1 && (entries < 2 || entries >= first || span > first-entries) ||
			current != 1 && (entries <= last || entries >= current || span > current-entries) {
			return table{}, invalid
		}
		data := make([]byte, count*entrySize)
		if err := readAt(reader, data, entries*sector); err != nil {
			return table{}, err
		}
		id := vhdx.GUID(header[56:72])
		if id.IsZero() || crc32.ChecksumIEEE(data) != le.Uint32(header[88:]) {
			return table{}, invalid
		}
		return table{id, first, last, data}, nil
	}
	primary, err := readTable(1, lastLBA)
	if err != nil {
		return gpt{}, err
	}
	backup, err := readTable(lastLBA, 1)
	if err != nil {
		return gpt{}, err
	}
	if primary.id != backup.id || primary.first != backup.first || primary.last != backup.last || !bytes.Equal(primary.data, backup.data) {
		return gpt{}, errors.New("primary and backup GPT disagree")
	}
	result := gpt{id: primary.id}
	seen := map[vhdx.GUID]bool{primary.id: true}
	previousEnd := primary.first
	for offset := 0; offset < len(primary.data); offset += 128 {
		entry := primary.data[offset : offset+128]
		kind, id := vhdx.GUID(entry[:16]), vhdx.GUID(entry[16:32])
		if kind.IsZero() {
			if !allBytes(entry, 0) {
				return gpt{}, errors.New("unused GPT entry contains data")
			}
			continue
		}
		first, last := le.Uint64(entry[32:]), le.Uint64(entry[40:])
		if id.IsZero() || seen[id] || first < previousEnd || last > primary.last || first > last {
			return gpt{}, errors.New("invalid or overlapping GPT partition")
		}
		seen[id] = true
		previousEnd = last + 1
		result.parts = append(result.parts, partition{uint32(offset/128 + 1), first, last - first + 1, id, kind})
	}
	return result, nil
}

func validatePartitionTypes(disk gpt, kinds ...string) error {
	if len(disk.parts) != len(kinds) {
		return errors.New("unexpected number of GPT partitions")
	}
	for index, part := range disk.parts {
		if part.number != uint32(index+1) || !strings.EqualFold(part.kind.String(), kinds[index]) {
			return fmt.Errorf("unexpected partition number or type for P%d", index+1)
		}
	}
	return nil
}

func validateOuter(registered profile, disk gpt) error {
	if err := validatePartitionTypes(disk, espType, msrType, linuxType, basicType); err != nil {
		return err
	}
	if disk.id != registered.disk || disk.parts[0].id != registered.esp || disk.parts[3].id != registered.cache {
		return errors.New("disk, ESP or WINCACHE GPT GUID differs from factory profile")
	}
	return nil
}

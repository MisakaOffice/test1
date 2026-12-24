package desktopvolume

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"strings"
)

func readGPT(disk io.ReaderAt, diskSize, sector uint64, profile Profile) (partition, partition, error) {
	invalid := errors.New("registered GPT disk or C:/ESP partition geometry could not be verified")
	if sector < 512 || sector > 4096 || !powerOfTwo(sector) || diskSize > math.MaxInt64 || diskSize%sector != 0 || diskSize/sector < 8 {
		return partition{}, partition{}, invalid
	}
	header := make([]byte, sector)
	if _, err := disk.ReadAt(header, int64(sector)); err != nil {
		return partition{}, partition{}, err
	}
	length := binary.LittleEndian.Uint32(header[12:])
	lastLBA := diskSize/sector - 1
	if string(header[:8]) != "EFI PART" || length < 92 || uint64(length) > sector ||
		binary.LittleEndian.Uint32(header[8:]) != 0x10000 || binary.LittleEndian.Uint64(header[24:]) != 1 ||
		binary.LittleEndian.Uint64(header[32:]) != lastLBA || !strings.EqualFold(gptUUID(header[56:72]), profile.DiskGUID) {
		return partition{}, partition{}, invalid
	}
	expected := binary.LittleEndian.Uint32(header[16:])
	clear(header[16:20])
	if crc32.ChecksumIEEE(header[:length]) != expected {
		return partition{}, partition{}, invalid
	}
	first, last := binary.LittleEndian.Uint64(header[40:]), binary.LittleEndian.Uint64(header[48:])
	table := binary.LittleEndian.Uint64(header[72:])
	count, entrySize := uint64(binary.LittleEndian.Uint32(header[80:])), uint64(binary.LittleEndian.Uint32(header[84:]))
	if count == 0 || entrySize < 128 || !powerOfTwo(entrySize) || count*entrySize > 1<<20 ||
		table < 2 || table >= first || (count*entrySize+sector-1)/sector > first-table || first > last || last >= lastLBA {
		return partition{}, partition{}, invalid
	}
	entries := make([]byte, count*entrySize)
	if _, err := disk.ReadAt(entries, int64(table*sector)); err != nil {
		return partition{}, partition{}, err
	}
	if crc32.ChecksumIEEE(entries) != binary.LittleEndian.Uint32(header[88:]) {
		return partition{}, partition{}, invalid
	}
	var esp, system partition
	seen := make(map[string]bool)
	var parts []partition
	for index := uint64(0); index < count; index++ {
		entry := entries[index*entrySize:]
		if allBytes(entry[:16], 0) {
			continue
		}
		uuid := gptUUID(entry[16:32])
		start, end := binary.LittleEndian.Uint64(entry[32:]), binary.LittleEndian.Uint64(entry[40:])
		if allBytes(entry[16:32], 0) || seen[uuid] || start < first || end > last || start > end {
			return partition{}, partition{}, invalid
		}
		seen[uuid] = true
		part := partition{uint32(index + 1), start, end - start + 1, uuid}
		parts = append(parts, part)
		kind := gptUUID(entry[:16])
		switch {
		case strings.EqualFold(uuid, profile.ESPPartUUID) && kind == espType:
			esp = part
		case strings.EqualFold(uuid, profile.OSPartUUID) && kind == basicDataType:
			system = part
		}
	}
	if esp.Number == 0 || system.Number == 0 {
		return partition{}, partition{}, invalid
	}
	for _, part := range parts {
		for _, protected := range []partition{esp, system} {
			if part.Number != protected.Number && part.Start < protected.Start+protected.Sectors && protected.Start < part.Start+part.Sectors {
				return partition{}, partition{}, invalid
			}
		}
	}
	return esp, system, nil
}

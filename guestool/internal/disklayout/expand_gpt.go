package disklayout

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"strings"
)

type expansionPartition struct {
	start uint64
	end   uint64
}

type expansionGPT struct {
	sector     uint64
	capacity   uint64
	lastUsable uint64
	backupLBA  uint64
	oldBackup  bool
	partitions [4]expansionPartition
}

func readExpansionGPT(reader io.ReaderAt, capacity, sector uint64, identity Identity) (expansionGPT, error) {
	var layout expansionGPT
	if !validSectorSize(sector) || capacity > math.MaxInt64 || capacity%sector != 0 || capacity < 2*gptEntryBytes+4*sector {
		return layout, errors.New("unsupported disk geometry")
	}
	if !validRegistration(nativeMounts, identity) {
		return layout, errors.New("invalid installed disk identity")
	}
	last := capacity/sector - 1
	tableSectors := gptEntryBytes / sector
	primary, err := expansionGPTHeader(reader, 1, sector)
	if err != nil {
		return layout, fmt.Errorf("primary GPT: %w", err)
	}
	oldLast := binary.LittleEndian.Uint64(primary[32:])
	if oldLast < 2*tableSectors+3 || oldLast > last {
		return layout, errors.New("primary GPT references an invalid backup location")
	}
	oldBackupTable := oldLast - tableSectors
	if binary.LittleEndian.Uint64(primary[72:]) != 2 || binary.LittleEndian.Uint64(primary[40:]) != 2+tableSectors ||
		binary.LittleEndian.Uint64(primary[48:]) != oldBackupTable-1 || !expansionGUIDMatches(primary[56:72], identity.DiskGUID) {
		return layout, errors.New("unexpected primary GPT geometry or disk GUID")
	}
	backup, err := expansionGPTHeader(reader, oldLast, sector)
	if err != nil {
		return layout, fmt.Errorf("backup GPT: %w", err)
	}
	if binary.LittleEndian.Uint64(backup[32:]) != 1 || binary.LittleEndian.Uint64(backup[72:]) != oldBackupTable ||
		!bytes.Equal(primary[40:72], backup[40:72]) || !bytes.Equal(primary[80:92], backup[80:92]) {
		return layout, errors.New("primary and backup GPT headers disagree")
	}
	entries, err := expansionRead(reader, 2*sector, gptEntryBytes)
	if err != nil {
		return layout, fmt.Errorf("read primary GPT entries: %w", err)
	}
	backupEntries, err := expansionRead(reader, oldBackupTable*sector, gptEntryBytes)
	if err != nil {
		return layout, fmt.Errorf("read backup GPT entries: %w", err)
	}
	if crc32.ChecksumIEEE(entries) != binary.LittleEndian.Uint32(primary[88:]) || !bytes.Equal(entries, backupEntries) {
		return layout, errors.New("bad CRC or conflicting GPT entry arrays")
	}
	mbr, err := expansionRead(reader, 0, sector)
	if err != nil {
		return layout, fmt.Errorf("read protective MBR: %w", err)
	}
	if !validExpansionMBR(mbr, oldLast, last) {
		return layout, errors.New("invalid or hybrid protective MBR")
	}
	if oldLast != last {
		newTail, err := expansionRead(reader, (last-tableSectors)*sector, gptEntryBytes+sector)
		if err != nil {
			return layout, fmt.Errorf("read new GPT destination: %w", err)
		}
		if !zeroExpansionBytes(newTail) {
			return layout, errors.New("old backup GPT found but the new GPT destination is not empty")
		}
	}
	parts, err := expansionGPTPartitions(entries, sector, oldBackupTable, identity)
	if err != nil {
		return layout, err
	}
	return expansionGPT{sector: sector, capacity: capacity, lastUsable: last - tableSectors - 1, backupLBA: oldLast, oldBackup: oldLast != last, partitions: parts}, nil
}

func expansionGPTHeader(reader io.ReaderAt, lba, sector uint64) ([]byte, error) {
	header, err := expansionRead(reader, lba*sector, sector)
	if err != nil {
		return nil, err
	}
	if string(header[:8]) != "EFI PART" || binary.LittleEndian.Uint32(header[8:]) != 0x10000 ||
		binary.LittleEndian.Uint32(header[12:]) != 92 || binary.LittleEndian.Uint32(header[20:]) != 0 ||
		binary.LittleEndian.Uint64(header[24:]) != lba || binary.LittleEndian.Uint32(header[80:]) != 128 ||
		binary.LittleEndian.Uint32(header[84:]) != 128 || !zeroExpansionBytes(header[92:]) {
		return nil, errors.New("unsupported GPT header")
	}
	savedCRC := binary.LittleEndian.Uint32(header[16:])
	clear(header[16:20])
	if crc32.ChecksumIEEE(header[:92]) != savedCRC {
		return nil, errors.New("bad GPT header CRC")
	}
	return header, nil
}

func expansionGPTPartitions(entries []byte, sector, backupTable uint64, identity Identity) ([4]expansionPartition, error) {
	var parts [4]expansionPartition
	if !zeroExpansionBytes(entries[4*128:]) {
		return parts, errors.New("unsupported layout: GPT must have only the four CloudOS entries")
	}
	seen := map[string]bool{}
	for _, guid := range []string{identity.DiskGUID, identity.ESPPARTUUID, identity.CloudPARTUUID, identity.CachePARTUUID} {
		var raw [16]byte
		putGPTGUID(raw[:], guid)
		seen[string(raw[:])] = true
	}
	nextStart := 2 + gptEntryBytes/sector
	for index, expected := range [...]struct {
		typeGUID, partGUID string
		minBytes           uint64
	}{
		{espType, identity.ESPPARTUUID, espSize}, {msrType, "", msrSize},
		{cloudType, identity.CloudPARTUUID, cloudRootReserve}, {cacheType, identity.CachePARTUUID, cacheSystemReserve},
	} {
		entry := entries[index*128 : (index+1)*128]
		partGUID := entry[16:32]
		if !expansionGUIDMatches(entry[:16], expected.typeGUID) ||
			(expected.partGUID != "" && !expansionGUIDMatches(partGUID, expected.partGUID)) ||
			(expected.partGUID == "" && (zeroExpansionBytes(partGUID) || seen[string(partGUID)])) {
			return parts, fmt.Errorf("GPT identity mismatch for P%d", index+1)
		}
		start, end := binary.LittleEndian.Uint64(entry[32:]), binary.LittleEndian.Uint64(entry[40:])
		if start < nextStart || end < start || end >= backupTable || (end-start+1)*sector < expected.minBytes ||
			(index == 1 && (end-start+1)*sector != msrSize) {
			return parts, fmt.Errorf("invalid or overlapping geometry for P%d", index+1)
		}
		nextStart = end + 1
		parts[index] = expansionPartition{start: start, end: end}
	}
	return parts, nil
}

func expansionGUIDMatches(raw []byte, guid string) bool {
	var expected [16]byte
	putGPTGUID(expected[:], strings.ToLower(guid))
	return bytes.Equal(raw, expected[:])
}

func validExpansionMBR(mbr []byte, oldLast, newLast uint64) bool {
	size := uint64(binary.LittleEndian.Uint32(mbr[458:]))
	return mbr[510] == 0x55 && mbr[511] == 0xaa && mbr[446] == 0 && mbr[450] == 0xee &&
		binary.LittleEndian.Uint32(mbr[454:]) == 1 && zeroExpansionBytes(mbr[462:510]) &&
		(size == math.MaxUint32 || size == oldLast || size == newLast)
}

func expansionRead(reader io.ReaderAt, offset, size uint64) ([]byte, error) {
	data := make([]byte, size)
	if count, err := reader.ReadAt(data, int64(offset)); count != len(data) || err != nil {
		return nil, errors.Join(io.ErrUnexpectedEOF, err)
	}
	return data, nil
}

func zeroExpansionBytes(data []byte) bool {
	for _, value := range data {
		if value != 0 {
			return false
		}
	}
	return true
}

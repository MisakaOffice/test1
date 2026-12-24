package userdisk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	sectorBytes       = 512
	partitionStartLBA = mib / sectorBytes
	gptEntryBytes     = 128
	gptEntryCount     = 128
	gptTableSectors   = gptEntryBytes * gptEntryCount / sectorBytes
	gptHeaderBytes    = 92
)

var basicDataGUID, _ = vhdx.ParseGUID("EBD0A0A2-B9E5-4433-87C0-68B6B72699C7")

func partitionSectors(capacity int64) int64 {
	return capacity/sectorBytes - partitionStartLBA - gptTableSectors - 1
}

func gptSectors(capacity int64, diskID, partitionID vhdx.GUID) []struct {
	lba  int64
	data []byte
} {
	lastLBA := capacity/sectorBytes - 1
	backupTable := lastLBA - gptTableSectors
	mbr := make([]byte, sectorBytes)
	copy(mbr[446:], []byte{0, 0, 2, 0, 0xee, 0xff, 0xff, 0xff})
	binary.LittleEndian.PutUint32(mbr[454:], 1)
	binary.LittleEndian.PutUint32(mbr[458:], uint32(min(lastLBA, 1<<32-1)))
	binary.LittleEndian.PutUint16(mbr[510:], 0xaa55)

	entries := make([]byte, gptEntryBytes*gptEntryCount)
	copy(entries, basicDataGUID[:])
	copy(entries[16:], partitionID[:])
	binary.LittleEndian.PutUint64(entries[32:], partitionStartLBA)
	binary.LittleEndian.PutUint64(entries[40:], uint64(backupTable-1))
	for index, character := range "CloudOS User Data" {
		binary.LittleEndian.PutUint16(entries[56+2*index:], uint16(character))
	}
	tableCRC := crc32.ChecksumIEEE(entries)
	header := func(current, alternate, table int64) []byte {
		data := make([]byte, sectorBytes)
		copy(data, "EFI PART")
		binary.LittleEndian.PutUint32(data[8:], 0x00010000)
		binary.LittleEndian.PutUint32(data[12:], gptHeaderBytes)
		binary.LittleEndian.PutUint64(data[24:], uint64(current))
		binary.LittleEndian.PutUint64(data[32:], uint64(alternate))
		binary.LittleEndian.PutUint64(data[40:], gptTableSectors+2)
		binary.LittleEndian.PutUint64(data[48:], uint64(backupTable-1))
		copy(data[56:], diskID[:])
		binary.LittleEndian.PutUint64(data[72:], uint64(table))
		binary.LittleEndian.PutUint32(data[80:], gptEntryCount)
		binary.LittleEndian.PutUint32(data[84:], gptEntryBytes)
		binary.LittleEndian.PutUint32(data[88:], tableCRC)
		binary.LittleEndian.PutUint32(data[16:], crc32.ChecksumIEEE(data[:gptHeaderBytes]))
		return data
	}
	return []struct {
		lba  int64
		data []byte
	}{
		{0, mbr}, {1, header(1, lastLBA, 2)}, {2, entries},
		{backupTable, entries}, {lastLBA, header(lastLBA, 1, backupTable)},
	}
}

func writeGPT(image io.WriterAt, capacity int64, diskID, partitionID vhdx.GUID) error {
	for _, sector := range gptSectors(capacity, diskID, partitionID) {
		if _, err := image.WriteAt(sector.data, sector.lba*sectorBytes); err != nil {
			return fmt.Errorf("write GPT at LBA %d: %w", sector.lba, err)
		}
	}
	return nil
}

func verifyGPT(image io.ReaderAt, capacity int64, diskID, partitionID vhdx.GUID) error {
	for _, sector := range gptSectors(capacity, diskID, partitionID) {
		data := make([]byte, len(sector.data))
		if _, err := image.ReadAt(data, sector.lba*sectorBytes); err != nil {
			return fmt.Errorf("read GPT at LBA %d: %w", sector.lba, err)
		}
		if !bytes.Equal(data, sector.data) {
			return fmt.Errorf("unexpected personal disk GPT at LBA %d", sector.lba)
		}
	}
	return nil
}

func verifyNTFS(image io.ReaderAt, startLBA, sectors int64) error {
	var boot, backup [sectorBytes]byte
	if _, err := image.ReadAt(boot[:], startLBA*sectorBytes); err != nil {
		return fmt.Errorf("read NTFS boot sector: %w", err)
	}
	if _, err := image.ReadAt(backup[:], (startLBA+sectors-1)*sectorBytes); err != nil {
		return fmt.Errorf("read NTFS backup boot sector: %w", err)
	}
	clusterSectors := uint64(boot[13])
	if !bytes.Equal(boot[3:11], []byte("NTFS    ")) || binary.LittleEndian.Uint16(boot[11:]) != sectorBytes ||
		clusterSectors != 8 || binary.LittleEndian.Uint32(boot[28:]) != partitionStartLBA ||
		binary.LittleEndian.Uint64(boot[40:]) != uint64(sectors-1) || binary.LittleEndian.Uint64(boot[72:]) == 0 ||
		binary.LittleEndian.Uint16(boot[510:]) != 0xaa55 || !bytes.Equal(boot[:], backup[:]) {
		return errors.New("invalid NTFS boot geometry or backup")
	}
	for _, position := range []int{48, 56} {
		cluster := binary.LittleEndian.Uint64(boot[position:])
		if cluster == 0 || cluster >= uint64(sectors-1)/clusterSectors {
			return errors.New("invalid NTFS MFT position")
		}
		var magic [4]byte
		if _, err := image.ReadAt(magic[:], (startLBA+int64(cluster*clusterSectors))*sectorBytes); err != nil {
			return fmt.Errorf("read NTFS MFT: %w", err)
		}
		if string(magic[:]) != "FILE" {
			return errors.New("invalid NTFS MFT signature")
		}
	}
	return nil
}

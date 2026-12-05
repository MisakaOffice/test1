package disklayout

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"strings"
	"unicode/utf16"
)

const gptPartitionLabelBytes = 72

type gptIDs struct {
	Identity
	msr string
}

func newGPTIDs() gptIDs {
	return gptIDs{
		Identity: Identity{
			DiskGUID:      newGUID(),
			ESPPARTUUID:   newGUID(),
			CloudPARTUUID: newGUID(),
			CachePARTUUID: newGUID(),
		},
		msr: newGUID(),
	}
}

func newGUID() string {
	var data [16]byte
	rand.Read(data[:])
	data[6] = data[6]&0x0f | 0x40
	data[8] = data[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", data[:4], data[4:6], data[6:8], data[8:10], data[10:])
}

func putGPTGUID(output []byte, guid string) {
	data, _ := hex.DecodeString(strings.ReplaceAll(guid, "-", ""))
	for index, source := range [16]int{3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15} {
		output[index] = data[source]
	}
}

func writeGPT(output io.WriterAt, plan Plan, sector uint64, ids gptIDs) error {
	for _, piece := range gptPieces(plan, sector, ids) {
		if _, err := output.WriteAt(piece.data, piece.offset); err != nil {
			return fmt.Errorf("write %s: %w", piece.label, err)
		}
	}
	return nil
}

type gptPiece struct {
	label  string
	offset int64
	data   []byte
}

func gptPieces(plan Plan, sector uint64, ids gptIDs) []gptPiece {
	last := plan.TotalBytes/sector - 1
	backupTable := last - gptEntryBytes/sector
	entries := make([]byte, gptEntryBytes)
	guids := [4]string{ids.ESPPARTUUID, ids.msr, ids.CloudPARTUUID, ids.CachePARTUUID}
	labels := [4]string{"ESP", "MSR", "CLOUDOS", "WINCACHE"}
	for index, partition := range plan.Partitions {
		entry := entries[index*128 : (index+1)*128]
		putGPTGUID(entry, partition.TypeGUID)
		putGPTGUID(entry[16:], guids[index])
		binary.LittleEndian.PutUint64(entry[32:], partition.OffsetBytes/sector)
		binary.LittleEndian.PutUint64(entry[40:], (partition.OffsetBytes+partition.SizeBytes)/sector-1)
		label := entry[56 : 56+gptPartitionLabelBytes]
		for letter, code := range utf16.Encode([]rune(labels[index])) {
			binary.LittleEndian.PutUint16(label[2*letter:], code)
		}
	}
	checksum := crc32.ChecksumIEEE(entries)
	return []gptPiece{
		{"backup GPT table", int64(backupTable * sector), entries},
		{"backup GPT header", int64(last * sector), gptHeader(sector, last, 1, backupTable, backupTable-1, ids.DiskGUID, checksum)},
		{"primary GPT table", int64(2 * sector), entries},
		{"primary GPT header", int64(sector), gptHeader(sector, 1, last, 2, backupTable-1, ids.DiskGUID, checksum)},
		{"protective MBR", 0, protectiveMBR(sector, last)},
	}
}

func gptHeader(sector, current, other, table, lastUsable uint64, diskGUID string, entriesCRC uint32) []byte {
	header := make([]byte, sector)
	copy(header, "EFI PART")
	binary.LittleEndian.PutUint32(header[8:], 0x00010000)
	binary.LittleEndian.PutUint32(header[12:], 92)
	binary.LittleEndian.PutUint64(header[24:], current)
	binary.LittleEndian.PutUint64(header[32:], other)
	binary.LittleEndian.PutUint64(header[40:], 2+gptEntryBytes/sector)
	binary.LittleEndian.PutUint64(header[48:], lastUsable)
	putGPTGUID(header[56:], diskGUID)
	binary.LittleEndian.PutUint64(header[72:], table)
	binary.LittleEndian.PutUint32(header[80:], 128)
	binary.LittleEndian.PutUint32(header[84:], 128)
	binary.LittleEndian.PutUint32(header[88:], entriesCRC)
	binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
	return header
}

func protectiveMBR(sector, lastLBA uint64) []byte {
	mbr := make([]byte, sector)
	copy(mbr[446:], []byte{0, 0, 2, 0, 0xee, 0xff, 0xff, 0xff})
	binary.LittleEndian.PutUint32(mbr[454:], 1)
	binary.LittleEndian.PutUint32(mbr[458:], uint32(min(lastLBA, math.MaxUint32)))
	mbr[510], mbr[511] = 0x55, 0xaa
	return mbr
}

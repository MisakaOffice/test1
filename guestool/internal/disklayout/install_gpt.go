package disklayout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"slices"
)

func verifyWrittenGPT(disk io.ReaderAt, plan Plan, sector uint64, ids gptIDs) error {
	for _, piece := range gptPieces(plan, sector, ids) {
		actual := make([]byte, len(piece.data))
		if _, err := disk.ReadAt(actual, piece.offset); err != nil || !bytes.Equal(actual, piece.data) {
			return errors.Join(fmt.Errorf("readback differs for %s", piece.label), err)
		}
	}
	return nil
}

type eraseGPT struct {
	fingerprint string
	guid        [16]byte
	partitions  []eraseGPTPart
}

type eraseGPTPart struct {
	number      int
	guid        [16]byte
	first, last uint64
}

func inspectEraseGPT(disk io.ReaderAt, size, sector uint64) (eraseGPT, error) {
	var result eraseGPT
	if !validSectorSize(sector) || size%sector != 0 || size > math.MaxInt64 || size/sector <= 2*(gptEntryBytes/sector+2) {
		return result, errors.New("invalid geometry for erasure GPT readback")
	}
	le := binary.LittleEndian
	last := size/sector - 1
	tableSectors := gptEntryBytes / sector
	primary, backup := make([]byte, 2*sector+gptEntryBytes), make([]byte, sector+gptEntryBytes)
	if _, err := disk.ReadAt(primary, 0); err != nil {
		return result, err
	}
	if _, err := disk.ReadAt(backup, int64((last-tableSectors)*sector)); err != nil {
		return result, err
	}
	mbr := primary[:sector]
	if mbr[450] != 0xee || le.Uint32(mbr[454:]) != 1 || le.Uint32(mbr[458:]) != uint32(min(last, math.MaxUint32)) ||
		!bytes.Equal(mbr[462:510], make([]byte, 48)) || mbr[510] != 0x55 || mbr[511] != 0xaa {
		return result, errors.New("erasure requires a non-hybrid protective MBR")
	}
	entries := primary[2*sector:]
	if !bytes.Equal(entries, backup[:gptEntryBytes]) {
		return result, errors.New("primary and backup GPT entries disagree")
	}
	entryCRC := crc32.ChecksumIEEE(entries)
	compare := func(header []byte, self, other, table uint64) bool {
		if string(header[:8]) != "EFI PART" || le.Uint32(header[8:]) != 0x10000 || le.Uint32(header[12:]) != 92 ||
			le.Uint64(header[24:]) != self || le.Uint64(header[32:]) != other || le.Uint64(header[72:]) != table ||
			le.Uint32(header[80:]) != 128 || le.Uint32(header[84:]) != 128 || le.Uint32(header[88:]) != entryCRC {
			return false
		}
		checksum := le.Uint32(header[16:])
		checked := slices.Clone(header[:92])
		clear(checked[16:20])
		return crc32.ChecksumIEEE(checked) == checksum
	}
	front, rear := primary[sector:2*sector], backup[gptEntryBytes:]
	if !compare(front, 1, last, 2) || !compare(rear, last, 1, last-tableSectors) || !bytes.Equal(front[40:72], rear[40:72]) {
		return result, errors.New("erasure requires matching, valid primary and backup GPT headers at the physical disk boundaries")
	}
	firstUsable, lastUsable := le.Uint64(front[40:]), le.Uint64(front[48:])
	if firstUsable < 2+tableSectors || lastUsable >= last-tableSectors || firstUsable > lastUsable {
		return result, errors.New("inconsistent GPT usable space")
	}
	var zeroGUID [16]byte
	copy(result.guid[:], front[56:72])
	for index := range 128 {
		entry := entries[index*128:][:128]
		if bytes.Equal(entry[:16], zeroGUID[:]) {
			continue
		}
		part := eraseGPTPart{number: index + 1, first: le.Uint64(entry[32:]), last: le.Uint64(entry[40:])}
		copy(part.guid[:], entry[16:32])
		if part.guid == zeroGUID || part.first < firstUsable || part.last > lastUsable || part.first > part.last ||
			slices.ContainsFunc(result.partitions, func(previous eraseGPTPart) bool {
				return part.guid == previous.guid || part.first <= previous.last && previous.first <= part.last
			}) {
			return eraseGPT{}, errors.New("invalid or overlapping target GPT partitions")
		}
		result.partitions = append(result.partitions, part)
	}
	result.fingerprint = fmt.Sprintf("%x", sha256.Sum256(append(primary, backup...)))
	return result, nil
}

func zeroConfirmedDisk(ctx context.Context, disk io.WriterAt, size int64) error {
	const chunk = 4 << 20
	zeros := make([]byte, chunk)
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		window := zeros[:min(size-offset, chunk)]
		count, err := disk.WriteAt(window, offset)
		if err != nil || count != len(window) {
			return fmt.Errorf("erase at byte %d: %w", offset, errors.Join(err, io.ErrShortWrite))
		}
		offset += int64(count)
	}
	return ctx.Err()
}

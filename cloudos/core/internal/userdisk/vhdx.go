package userdisk

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sort"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	blockBytes          = 2 * mib
	chunkBlocks         = (1 << 23) * sectorBytes / blockBytes
	containerHeadroom   = 16 * mib
	growthSafetyBytes   = 4 * mib
	imageAllocationSlop = mib
	metadataTableBytes  = 64 << 10
	batOffsetMask       = (1<<64 - 1) &^ (mib - 1)
)

var (
	batRegionID, _      = vhdx.ParseGUID("2DC27766-F623-4200-9D64-115E9BFD4A08")
	metadataRegionID, _ = vhdx.ParseGUID("8B7CA206-4790-4B9A-B8FE-575F050F886E")
	page83ID, _         = vhdx.ParseGUID("BECA12AB-B2E6-4523-93EF-C309E000C746")
	crc32c              = crc32.MakeTable(crc32.Castagnoli)
)

type fileRange struct{ start, end int64 }

type containerLayout struct {
	bat, metadata fileRange
	idOffset      int64
}

func roundedBlocks(capacity int64) int64 { return (capacity + blockBytes - 1) / blockBytes }

func batEntries(blocks int64) int64 { return blocks + (blocks-1)/chunkBlocks }

func batSize(capacity int64) int64 {
	return (batEntries(roundedBlocks(capacity))*8 + mib - 1) / mib * mib
}

func creationBudget(capacity int64) int64 {
	return capacity + roundedBlocks(capacity)*blockBytes + batSize(capacity) + containerHeadroom + growthSafetyBytes
}

func allZero(data, zeros []byte) bool { return bytes.Equal(data, zeros[:len(data)]) }

func readLayout(r io.ReaderAt, fileSize, capacity int64) (containerLayout, error) {
	var layout containerLayout
	table := make([]byte, metadataTableBytes)
	backup := make([]byte, metadataTableBytes)
	if _, err := r.ReadAt(table, 192<<10); err != nil {
		return layout, err
	}
	if _, err := r.ReadAt(backup, 256<<10); err != nil {
		return layout, err
	}
	if !bytes.Equal(table, backup) || string(table[:4]) != "regi" || binary.LittleEndian.Uint32(table[8:]) != 2 {
		return layout, errors.New("invalid or inconsistent VHDX region tables")
	}
	checksum := binary.LittleEndian.Uint32(table[4:])
	clear(table[4:8])
	if crc32.Checksum(table, crc32c) != checksum {
		return layout, errors.New("invalid VHDX region CRC")
	}
	for _, offset := range []int{16, 48} {
		entry := table[offset : offset+32]
		start := binary.LittleEndian.Uint64(entry[16:])
		length := binary.LittleEndian.Uint32(entry[24:])
		if start < 2*mib || start%mib != 0 || length == 0 || length%mib != 0 ||
			start > uint64(fileSize) || uint64(length) > uint64(fileSize)-start {
			return layout, errors.New("invalid VHDX region extent")
		}
		region := fileRange{int64(start), int64(start) + int64(length)}
		switch vhdx.GUID(entry[:16]) {
		case batRegionID:
			if layout.bat != (fileRange{}) || int64(length) != batSize(capacity) {
				return layout, errors.New("invalid VHDX BAT region size")
			}
			layout.bat = region
		case metadataRegionID:
			if layout.metadata != (fileRange{}) || length != mib {
				return layout, errors.New("invalid VHDX metadata region size")
			}
			layout.metadata = region
		default:
			return layout, errors.New("unexpected VHDX region")
		}
	}
	if overlaps(layout.bat, layout.metadata) || max(layout.bat.end, layout.metadata.end) > batSize(capacity)+containerHeadroom {
		return layout, errors.New("invalid VHDX container metadata placement")
	}
	if _, err := r.ReadAt(table, layout.metadata.start); err != nil {
		return layout, err
	}
	count := binary.LittleEndian.Uint16(table[10:])
	if string(table[:8]) != "metadata" || count < 5 || count > 32 {
		return layout, errors.New("invalid VHDX metadata table")
	}
	ids := make(map[vhdx.GUID]bool, count)
	ranges := make([]fileRange, 0, count)
	for index := 0; index < int(count); index++ {
		entry := table[32+index*32:][:32]
		id := vhdx.GUID(entry[:16])
		offset := binary.LittleEndian.Uint32(entry[16:])
		length := binary.LittleEndian.Uint32(entry[20:])
		if ids[id] || offset < metadataTableBytes || length == 0 || length > 64<<10 || uint64(offset)+uint64(length) > mib {
			return layout, errors.New("invalid or duplicate VHDX metadata item")
		}
		ids[id] = true
		region := fileRange{int64(offset), int64(offset) + int64(length)}
		for _, previous := range ranges {
			if overlaps(previous, region) {
				return layout, errors.New("overlapping VHDX metadata items")
			}
		}
		ranges = append(ranges, region)
		if id == page83ID {
			if length != 16 {
				return layout, errors.New("invalid VHDX page 83 identifier")
			}
			layout.idOffset = layout.metadata.start + int64(offset)
		}
	}
	if layout.idOffset == 0 {
		return layout, errors.New("VHDX disk identifier is missing")
	}
	return layout, nil
}

func overlaps(left, right fileRange) bool { return left.start < right.end && right.start < left.end }

type payload struct {
	source   io.ReaderAt
	capacity int64
	offsets  []int64
}

func readPayload(ctx context.Context, source io.ReaderAt, layout containerLayout, capacity, fileSize int64) (payload, int64, error) {
	blocks := roundedBlocks(capacity)
	image := payload{source: source, capacity: capacity, offsets: make([]int64, blocks)}
	table := make([]byte, layout.bat.end-layout.bat.start)
	if _, err := source.ReadAt(table, layout.bat.start); err != nil {
		return payload{}, 0, err
	}
	var mapped int64
	spans := make([]fileRange, 0)
	for position := int64(0); position < int64(len(table))/8; position++ {
		if position%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return payload{}, 0, err
			}
		}
		value := binary.LittleEndian.Uint64(table[position*8:])
		if position >= batEntries(blocks) || position%(chunkBlocks+1) == chunkBlocks {
			if value != 0 {
				return payload{}, 0, errors.New("unexpected VHDX bitmap or trailing BAT entry")
			}
			continue
		}
		if value & ^uint64(batOffsetMask|7) != 0 {
			return payload{}, 0, errors.New("invalid reserved VHDX BAT bits")
		}
		index := position - position/(chunkBlocks+1)
		switch value & 7 {
		case vhdx.PayloadBlockNotPresent, vhdx.PayloadBlockUndefined, vhdx.PayloadBlockZero, vhdx.PayloadBlockUnmapped:
			continue
		case vhdx.PayloadBlockFullyPresent:
			start := value & batOffsetMask
			length := min(int64(blockBytes), capacity-index*blockBytes)
			if start < 2*mib || start > uint64(fileSize) || uint64(length) > uint64(fileSize)-start {
				return payload{}, 0, errors.New("VHDX payload BAT entry exceeds the file")
			}
			span := fileRange{int64(start), int64(start) + length}
			if overlaps(span, layout.metadata) || overlaps(span, layout.bat) {
				return payload{}, 0, errors.New("VHDX payload overlaps container metadata")
			}
			image.offsets[index] = span.start
			spans = append(spans, span)
			mapped += length
		default:
			return payload{}, 0, errors.New("unexpected VHDX payload BAT state")
		}
	}
	sort.Slice(spans, func(left, right int) bool { return spans[left].start < spans[right].start })
	for index := 1; index < len(spans); index++ {
		if overlaps(spans[index-1], spans[index]) {
			return payload{}, 0, errors.New("overlapping VHDX payload blocks")
		}
	}
	return image, mapped, ctx.Err()
}

func (image payload) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 || offset > image.capacity {
		return 0, errors.New("invalid virtual disk read offset")
	}
	var count int
	for len(data) != 0 {
		if offset == image.capacity {
			return count, io.EOF
		}
		within := offset % blockBytes
		length := min(int64(len(data)), int64(blockBytes)-within, image.capacity-offset)
		window := data[:length]
		base := image.offsets[offset/blockBytes]
		if base == 0 {
			clear(window)
		} else {
			read, err := image.source.ReadAt(window, base+within)
			if err != nil {
				return count + read, fmt.Errorf("read VHDX payload: %w", err)
			}
		}
		count += len(window)
		offset += length
		data = data[length:]
	}
	return count, nil
}

func remainingGrowth(capacity, fileSize, physicalAllocation, mappedPayload int64) int64 {
	credit := max(min(physicalAllocation, fileSize)-(fileSize-mappedPayload)-imageAllocationSlop, 0)
	return roundedBlocks(capacity)*blockBytes - credit + growthSafetyBytes
}

package vhdx

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

type ParentLocator struct {
	LocatorType GUID              `json:"locator_type"`
	Entries     map[string]string `json:"entries"`
}

// Linkage returns the parent DataWriteGuid recorded in the locator.
func (p *ParentLocator) Linkage() (GUID, error) {
	if p == nil {
		return GUID{}, errors.New("no parent locator")
	}
	return ParseGUID(p.Entries[ParentKeyLinkage])
}

type Info struct {
	Creator              string         `json:"creator"`
	FileSize             int64          `json:"file_size"`
	HeaderSequence       uint64         `json:"header_sequence"`
	FileWriteGUID        GUID           `json:"file_write_guid"`
	DataWriteGUID        GUID           `json:"data_write_guid"`
	LogGUID              GUID           `json:"log_guid"`
	LogOffset            uint64         `json:"log_offset"`
	LogLength            uint32         `json:"log_length"`
	BATOffset            uint64         `json:"bat_offset"`
	BATLength            uint32         `json:"bat_length"`
	MetadataOffset       uint64         `json:"metadata_offset"`
	MetadataLength       uint32         `json:"metadata_length"`
	BlockSize            uint32         `json:"block_size"`
	LeaveBlocksAllocated bool           `json:"leave_blocks_allocated"`
	HasParent            bool           `json:"has_parent"`
	VirtualDiskSize      uint64         `json:"virtual_disk_size"`
	VirtualDiskID        GUID           `json:"virtual_disk_id"`
	LogicalSectorSize    uint32         `json:"logical_sector_size"`
	PhysicalSectorSize   uint32         `json:"physical_sector_size"`
	Parent               *ParentLocator `json:"parent,omitempty"`
}

// HasPendingLog reports whether the file has a log that must be replayed
// before its contents can be trusted.
func (i *Info) HasPendingLog() bool {
	return !i.LogGUID.IsZero()
}

// IsDynamicBase reports whether the file is a standalone (parentless) dynamic
// VHDX, i.e. a base whose payload blocks may be absent and read as zero.
func (i *Info) IsDynamicBase() bool {
	return !i.HasParent && !i.LeaveBlocksAllocated
}

func Inspect(path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	info, err := inspect(f, st.Size())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return info, nil
}

type rawHeader struct {
	sequence      uint64
	fileWriteGUID GUID
	dataWriteGUID GUID
	logGUID       GUID
	logVersion    uint16
	version       uint16
	logLength     uint32
	logOffset     uint64
}

type regionEntry struct {
	guid     GUID
	offset   uint64
	length   uint32
	required bool
}

type metadataEntry struct {
	guid   GUID
	offset uint32
	length uint32
	flags  uint32
}

func ReadFull(r io.ReaderAt, off int64, n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, off); err != nil {
		return nil, err
	}
	return buf, nil
}

func inspect(r io.ReaderAt, size int64) (*Info, error) {
	if size < 1*MiB {
		return nil, errors.New("file is too small to be a VHDX")
	}
	ident, err := ReadFull(r, 0, 8+512)
	if err != nil {
		return nil, fmt.Errorf("read file identifier: %w", err)
	}
	if !bytes.Equal(ident[:8], SignatureFile) {
		return nil, errors.New("missing vhdxfile signature")
	}
	info := &Info{Creator: decodeUTF16(ident[8:]), FileSize: size}

	h, err := readCurrentHeader(r)
	if err != nil {
		return nil, err
	}
	info.HeaderSequence = h.sequence
	info.FileWriteGUID = h.fileWriteGUID
	info.DataWriteGUID = h.dataWriteGUID
	info.LogGUID = h.logGUID
	info.LogOffset = h.logOffset
	info.LogLength = h.logLength

	regions, err := readRegionTable(r, RegionTable1Offset)
	if err != nil {
		regions, err = readRegionTable(r, RegionTable2Offset)
		if err != nil {
			return nil, fmt.Errorf("both region tables are invalid: %w", err)
		}
	}
	var haveBAT, haveMeta bool
	for _, e := range regions {
		switch e.guid {
		case RegionBAT:
			info.BATOffset, info.BATLength, haveBAT = e.offset, e.length, true
		case RegionMetadata:
			info.MetadataOffset, info.MetadataLength, haveMeta = e.offset, e.length, true
		default:
			if e.required {
				return nil, fmt.Errorf("unsupported required region %s", e.guid)
			}
		}
	}
	if !haveBAT || !haveMeta {
		return nil, errors.New("region table lacks BAT or metadata region")
	}
	if int64(info.BATOffset)+int64(info.BATLength) > size || int64(info.MetadataOffset)+int64(info.MetadataLength) > size {
		return nil, errors.New("region extends beyond end of file")
	}
	if err := readMetadata(r, info); err != nil {
		return nil, err
	}
	if err := validateInfo(info); err != nil {
		return nil, err
	}
	return info, nil
}

func parseHeader(buf []byte) (rawHeader, bool) {
	var h rawHeader
	if !bytes.Equal(buf[:4], SignatureHeader) {
		return h, false
	}
	if binary.LittleEndian.Uint32(buf[4:]) != ChecksumAt(buf, 4) {
		return h, false
	}
	h.sequence = binary.LittleEndian.Uint64(buf[8:])
	copy(h.fileWriteGUID[:], buf[16:32])
	copy(h.dataWriteGUID[:], buf[32:48])
	copy(h.logGUID[:], buf[48:64])
	h.logVersion = binary.LittleEndian.Uint16(buf[64:])
	h.version = binary.LittleEndian.Uint16(buf[66:])
	h.logLength = binary.LittleEndian.Uint32(buf[68:])
	h.logOffset = binary.LittleEndian.Uint64(buf[72:])
	return h, true
}

func readCurrentHeader(r io.ReaderAt) (rawHeader, error) {
	var candidates []rawHeader
	for _, off := range []int64{Header1Offset, Header2Offset} {
		buf, err := ReadFull(r, off, HeaderSize)
		if err != nil {
			continue
		}
		if h, ok := parseHeader(buf); ok {
			candidates = append(candidates, h)
		}
	}
	if len(candidates) == 0 {
		return rawHeader{}, errors.New("no valid VHDX header")
	}
	current := candidates[0]
	for _, c := range candidates[1:] {
		if c.sequence > current.sequence {
			current = c
		}
	}
	if current.version != 1 {
		return rawHeader{}, fmt.Errorf("unsupported VHDX version %d", current.version)
	}
	return current, nil
}

func readRegionTable(r io.ReaderAt, off int64) ([]regionEntry, error) {
	buf, err := ReadFull(r, off, RegionTableSize)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(buf[:4], SignatureRegion) {
		return nil, errors.New("missing region table signature")
	}
	if binary.LittleEndian.Uint32(buf[4:]) != ChecksumAt(buf, 4) {
		return nil, errors.New("region table checksum mismatch")
	}
	count := binary.LittleEndian.Uint32(buf[8:])
	if count > maxTableEntries {
		return nil, fmt.Errorf("region table entry count %d too large", count)
	}
	entries := make([]regionEntry, 0, count)
	for i := uint32(0); i < count; i++ {
		e := buf[16+i*32 : 16+(i+1)*32]
		var re regionEntry
		copy(re.guid[:], e[0:16])
		re.offset = binary.LittleEndian.Uint64(e[16:])
		re.length = binary.LittleEndian.Uint32(e[24:])
		re.required = binary.LittleEndian.Uint32(e[28:])&1 == 1
		entries = append(entries, re)
	}
	return entries, nil
}

func readMetadata(r io.ReaderAt, info *Info) error {
	if info.MetadataLength < MetadataTableSize {
		return errors.New("metadata region is too small")
	}
	table, err := ReadFull(r, int64(info.MetadataOffset), MetadataTableSize)
	if err != nil {
		return fmt.Errorf("read metadata table: %w", err)
	}
	if !bytes.Equal(table[:8], SignatureMetadata) {
		return errors.New("missing metadata table signature")
	}
	count := binary.LittleEndian.Uint16(table[10:])
	if count > maxTableEntries {
		return fmt.Errorf("metadata entry count %d too large", count)
	}
	seen := map[GUID]bool{}
	for i := 0; i < int(count); i++ {
		e := table[32+i*32 : 32+(i+1)*32]
		var me metadataEntry
		copy(me.guid[:], e[0:16])
		me.offset = binary.LittleEndian.Uint32(e[16:])
		me.length = binary.LittleEndian.Uint32(e[20:])
		me.flags = binary.LittleEndian.Uint32(e[24:])
		if me.length == 0 {
			continue
		}
		if uint64(me.offset) < MetadataTableSize || uint64(me.offset)+uint64(me.length) > uint64(info.MetadataLength) {
			return fmt.Errorf("metadata item %s out of bounds", me.guid)
		}
		data, err := ReadFull(r, int64(info.MetadataOffset)+int64(me.offset), int(me.length))
		if err != nil {
			return fmt.Errorf("read metadata item %s: %w", me.guid, err)
		}
		if err := applyMetadataItem(info, me, data); err != nil {
			return err
		}
		seen[me.guid] = true
	}
	for _, required := range []GUID{MetaFileParameters, MetaVirtualDiskSize, MetaLogicalSectorSize, MetaPhysicalSectorSize} {
		if !seen[required] {
			return fmt.Errorf("required metadata item %s is missing", required)
		}
	}
	if info.HasParent && !seen[MetaParentLocator] {
		return errors.New("differencing disk lacks a parent locator")
	}
	return nil
}

func applyMetadataItem(info *Info, me metadataEntry, data []byte) error {
	need := func(n int) error {
		if len(data) < n {
			return fmt.Errorf("metadata item %s too short", me.guid)
		}
		return nil
	}
	switch me.guid {
	case MetaFileParameters:
		if err := need(8); err != nil {
			return err
		}
		info.BlockSize = binary.LittleEndian.Uint32(data[0:])
		flags := binary.LittleEndian.Uint32(data[4:])
		info.LeaveBlocksAllocated = flags&fileParamLeaveBlocksAllocated != 0
		info.HasParent = flags&FileParamHasParent != 0
	case MetaVirtualDiskSize:
		if err := need(8); err != nil {
			return err
		}
		info.VirtualDiskSize = binary.LittleEndian.Uint64(data)
	case MetaPage83Data:
		if err := need(16); err != nil {
			return err
		}
		copy(info.VirtualDiskID[:], data[:16])
	case MetaLogicalSectorSize:
		if err := need(4); err != nil {
			return err
		}
		info.LogicalSectorSize = binary.LittleEndian.Uint32(data)
	case MetaPhysicalSectorSize:
		if err := need(4); err != nil {
			return err
		}
		info.PhysicalSectorSize = binary.LittleEndian.Uint32(data)
	case MetaParentLocator:
		loc, err := parseParentLocator(data)
		if err != nil {
			return err
		}
		info.Parent = loc
	default:
		if me.flags&MetadataFlagIsRequired != 0 {
			return fmt.Errorf("unsupported required metadata item %s", me.guid)
		}
	}
	return nil
}

func parseParentLocator(data []byte) (*ParentLocator, error) {
	if len(data) < 20 {
		return nil, errors.New("parent locator too short")
	}
	loc := &ParentLocator{Entries: map[string]string{}}
	copy(loc.LocatorType[:], data[0:16])
	count := int(binary.LittleEndian.Uint16(data[18:]))
	if 20+count*12 > len(data) {
		return nil, errors.New("parent locator entries out of bounds")
	}
	slice := func(off uint32, n uint16) ([]byte, error) {
		end := uint64(off) + uint64(n)
		if end > uint64(len(data)) {
			return nil, errors.New("parent locator key/value out of bounds")
		}
		return data[off:end], nil
	}
	for i := 0; i < count; i++ {
		e := data[20+i*12:]
		key, err := slice(binary.LittleEndian.Uint32(e[0:]), binary.LittleEndian.Uint16(e[8:]))
		if err != nil {
			return nil, err
		}
		value, err := slice(binary.LittleEndian.Uint32(e[4:]), binary.LittleEndian.Uint16(e[10:]))
		if err != nil {
			return nil, err
		}
		loc.Entries[decodeUTF16(key)] = decodeUTF16(value)
	}
	return loc, nil
}

func validateInfo(info *Info) error {
	if info.BlockSize < MinBlockSize || info.BlockSize > MaxBlockSize || !IsPowerOfTwo(uint64(info.BlockSize)) {
		return fmt.Errorf("invalid block size %d", info.BlockSize)
	}
	if info.LogicalSectorSize != 512 && info.LogicalSectorSize != 4096 {
		return fmt.Errorf("invalid logical sector size %d", info.LogicalSectorSize)
	}
	if info.PhysicalSectorSize != 512 && info.PhysicalSectorSize != 4096 {
		return fmt.Errorf("invalid physical sector size %d", info.PhysicalSectorSize)
	}
	if info.VirtualDiskSize == 0 || info.VirtualDiskSize%uint64(info.LogicalSectorSize) != 0 {
		return fmt.Errorf("invalid virtual disk size %d", info.VirtualDiskSize)
	}
	need := BatEntryCount(info.VirtualDiskSize, info.LogicalSectorSize, info.BlockSize, info.HasParent) * 8
	if uint64(info.BATLength) < need {
		return fmt.Errorf("BAT region holds %d bytes but %d are required", info.BATLength, need)
	}
	if info.HasParent {
		if info.Parent.LocatorType != ParentLocatorTypeVHDX {
			return fmt.Errorf("unsupported parent locator type %s", info.Parent.LocatorType)
		}
		if _, err := info.Parent.Linkage(); err != nil {
			return fmt.Errorf("invalid parent_linkage: %w", err)
		}
	}
	return nil
}

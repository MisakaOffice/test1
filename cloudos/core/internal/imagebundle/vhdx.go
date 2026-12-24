package imagebundle

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math/bits"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

var le = binary.LittleEndian
var castagnoli = crc32.MakeTable(crc32.Castagnoli)

const mib = 1 << 20

var (
	batID, _     = vhdx.ParseGUID("2DC27766-F623-4200-9D64-115E9BFD4A08")
	metaID, _    = vhdx.ParseGUID("8B7CA206-4790-4B9A-B8FE-575F050F886E")
	paramsID, _  = vhdx.ParseGUID("CAA16737-FA36-4D43-B3B6-33F0AA44E76B")
	sizeID, _    = vhdx.ParseGUID("2FA54224-CD1B-4876-B211-5DBED83BF4B8")
	diskID, _    = vhdx.ParseGUID("BECA12AB-B2E6-4523-93EF-C309E000C746")
	logicalID, _ = vhdx.ParseGUID("8141BF1D-A96F-4709-BA47-F233A8FAAB5F")
	physID, _    = vhdx.ParseGUID("CDA348C7-445D-4471-9CC9-E9885251C556")
	parentID, _  = vhdx.ParseGUID("A8D35F2D-B30B-454D-ABF7-D3D84834AB0C")
	msrID, _     = vhdx.ParseGUID("E3C9E316-0B5C-4DB8-817D-F92DF00215AE")
	basicID, _   = vhdx.ParseGUID("EBD0A0A2-B9E5-4433-87C0-68B6B72699C7")
)

type extent struct{ start, end uint64 }

type vhdDisk struct {
	file                       io.ReaderAt
	size, sector, physical     uint64
	block, ratio               uint64
	disk, fileWrite, dataWrite vhdx.GUID
	linkage                    vhdx.GUID
	parent                     *vhdDisk
	bat                        []byte
}

func inspectMembers(readers []io.ReaderAt, members []Member, compare bool) error {
	var base *vhdDisk
	var identity []byte
	for index, member := range members {
		disk, err := openVHD(readers[index], uint64(member.Size), base)
		if err != nil {
			return fmt.Errorf("%s: %w", member.Slot, err)
		}
		layout, err := windowsLayout(disk)
		if err != nil {
			return fmt.Errorf("%s: %w", member.Slot, err)
		}
		if base == nil {
			base, identity = disk, layout
		} else if !bytes.Equal(identity, layout) {
			return fmt.Errorf("%w: V1 GPT or NTFS identity differs from V0", ErrFormat)
		}
		actual := member
		actual.VirtualSize, actual.VirtualDiskID = int64(disk.size), disk.disk.String()
		actual.FileWriteGUID, actual.DataWriteGUID = disk.fileWrite.String(), disk.dataWrite.String()
		actual.ParentDataGUID = ""
		if disk.parent != nil {
			actual.ParentDataGUID = disk.linkage.String()
		}
		if compare && actual != member {
			return fmt.Errorf("%w: %s VHDX metadata does not match manifest", ErrIntegrity, member.Slot)
		}
		members[index] = actual
	}
	return nil
}

func vhdError(msg string) error { return fmt.Errorf("%w: VHDX: %s", ErrFormat, msg) }

func validCRC(data []byte) bool {
	crc := le.Uint32(data[4:])
	clear(data[4:8])
	valid := crc32.Checksum(data, castagnoli) == crc
	le.PutUint32(data[4:], crc)
	return valid
}

func openVHD(file io.ReaderAt, length uint64, parent *vhdDisk) (*vhdDisk, error) {
	if length < 4*mib || length > MaxMemberSize || length%512 != 0 {
		return nil, vhdError("file length outside limits")
	}
	read := func(start, length uint64) ([]byte, error) {
		data := make([]byte, length)
		return data, readAt(file, data, int64(start))
	}
	signature, err := read(0, 8)
	if err != nil {
		return nil, err
	}
	if string(signature) != "vhdxfile" {
		return nil, vhdError("bad file signature")
	}
	headers := [2][]byte{}
	for index := range headers {
		header, err := read(uint64(index+1)*Alignment, 4096)
		if err != nil {
			return nil, err
		}
		if string(header[:4]) != "head" || !validCRC(header) || le.Uint16(header[64:]) != 0 || le.Uint16(header[66:]) != 1 {
			return nil, vhdError("invalid redundant header")
		}
		headers[index] = header
	}
	current := headers[0]
	if left, right := le.Uint64(headers[0][8:]), le.Uint64(headers[1][8:]); left == right && !bytes.Equal(headers[0], headers[1]) {
		return nil, vhdError("ambiguous header sequence")
	} else if right > left {
		current = headers[1]
	}
	disk := &vhdDisk{file: file, parent: parent, fileWrite: vhdx.GUID(current[16:32]), dataWrite: vhdx.GUID(current[32:48])}
	if !allZero(current[48:64]) || disk.fileWrite.IsZero() || disk.dataWrite.IsZero() {
		return nil, vhdError("pending log or missing write GUIDs")
	}
	ranges := []extent{{0, mib}}
	addExtent := func(start, span uint64) bool {
		if start < mib || start%mib != 0 || span == 0 || span%mib != 0 || start > length || span > length-start {
			return false
		}
		ranges = append(ranges, extent{start, start + span})
		return true
	}
	logLength, logOffset := uint64(le.Uint32(current[68:])), le.Uint64(current[72:])
	if logLength > 32*mib || !addExtent(logOffset, logLength) {
		return nil, vhdError("invalid log span")
	}
	region, err := read(3*Alignment, Alignment)
	if err != nil {
		return nil, err
	}
	other, err := read(4*Alignment, Alignment)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(region, other) || string(region[:4]) != "regi" || !validCRC(region) || le.Uint32(region[8:]) != 2 || le.Uint32(region[12:]) != 0 {
		return nil, vhdError("invalid redundant region tables")
	}
	var batOffset, batLength, metaOffset, metaLength uint64
	for index := range 2 {
		entry := region[16+32*index:]
		start, span := le.Uint64(entry[16:]), uint64(le.Uint32(entry[24:]))
		if le.Uint32(entry[28:]) > 1 || !addExtent(start, span) {
			return nil, vhdError("invalid region span or flags")
		}
		switch vhdx.GUID(entry[:16]) {
		case batID:
			batOffset, batLength = start, span
		case metaID:
			metaOffset, metaLength = start, span
		default:
			return nil, vhdError("unknown region type")
		}
	}
	if batLength == 0 || batLength > 8*mib || metaLength == 0 || metaLength > 8*mib {
		return nil, vhdError("missing or oversized metadata/BAT region")
	}
	meta, err := read(metaOffset, Alignment)
	if err != nil {
		return nil, err
	}
	count := int(le.Uint16(meta[10:]))
	expect := 5
	if parent != nil {
		expect++
	}
	if string(meta[:8]) != "metadata" || count != expect || !allZero(meta[8:10]) || !allZero(meta[12:32]) {
		return nil, vhdError("unexpected metadata table")
	}
	fields := map[vhdx.GUID]uint64{paramsID: 8, sizeID: 8, diskID: 16, logicalID: 4, physID: 4}
	if parent != nil {
		fields[parentID] = 0
	}
	var metadataExtents []extent
	var fileFlags uint32
	for index := range count {
		entry := meta[32+32*index:]
		id := vhdx.GUID(entry[:16])
		offset, span := uint64(le.Uint32(entry[16:])), uint64(le.Uint32(entry[20:]))
		want, known := fields[id]
		if !known || offset < Alignment || span < 4 || span > 8192 || offset+span > metaLength || want != 0 && span != want ||
			le.Uint32(entry[24:])&^uint32(7) != 0 || le.Uint32(entry[28:]) != 0 {
			return nil, vhdError("invalid or repeated metadata item")
		}
		delete(fields, id)
		metadataExtents = append(metadataExtents, extent{offset, offset + span})
		value, err := read(metaOffset+offset, span)
		if err != nil {
			return nil, err
		}
		switch id {
		case paramsID:
			disk.block, fileFlags = uint64(le.Uint32(value)), le.Uint32(value[4:])
		case sizeID:
			disk.size = le.Uint64(value)
		case diskID:
			disk.disk = vhdx.GUID(value)
		case logicalID:
			disk.sector = uint64(le.Uint32(value))
		case physID:
			disk.physical = uint64(le.Uint32(value))
		case parentID:
			disk.linkage, err = parentLocator(value)
			if err != nil {
				return nil, err
			}
		}
	}
	if !disjoint(metadataExtents) || disk.size < mib || disk.size > MaxMemberSize || disk.block < mib || disk.block > 256*mib || bits.OnesCount64(disk.block) != 1 ||
		(disk.sector != 512 && disk.sector != 4096) || (disk.physical != 512 && disk.physical != 4096) || disk.physical < disk.sector ||
		disk.size%disk.sector != 0 || disk.disk.IsZero() || fileFlags&^uint32(3) != 0 || parent == nil && fileFlags&2 != 0 {
		return nil, vhdError("invalid geometry or flags")
	}
	if parent != nil && (fileFlags != 2 || disk.linkage != parent.dataWrite || disk.disk != parent.disk || disk.size != parent.size ||
		disk.sector != parent.sector || disk.physical != parent.physical || disk.dataWrite == parent.dataWrite || disk.fileWrite == parent.fileWrite) {
		return nil, vhdError("V1 must directly reference V0 with matching geometry")
	}
	disk.ratio = (1 << 23) * disk.sector / disk.block
	disk.bat, err = read(batOffset, batLength)
	if err != nil {
		return nil, err
	}
	blocks := ceilDiv(disk.size, disk.block)
	chunks := ceilDiv(blocks, disk.ratio)
	var position uint64
	for chunk := range chunks {
		count := min(disk.ratio, blocks-chunk*disk.ratio)
		if parent != nil {
			count = disk.ratio
		}
		partial := false
		for index := range count {
			if position >= uint64(len(disk.bat))/8 {
				return nil, vhdError("short BAT")
			}
			entry := disk.batEntry(position)
			position++
			state, offset := entry&7, entry&^uint64(mib-1)
			// A fixed base (fileFlags&1) must be fully present; a dynamic base
			// may carry NotPresent (0) or Zero (2) blocks, which read as zero.
			if entry&uint64(mib-8) != 0 || chunk*disk.ratio+index >= blocks && entry != 0 ||
				parent == nil && fileFlags&1 != 0 && state != 6 {
				return nil, vhdError("unexpected payload BAT flags")
			}
			switch state {
			case 0, 2:
				if offset != 0 {
					return nil, vhdError("offset on absent payload")
				}
			case 1, 3:
				if parent == nil || offset != 0 && !addExtent(offset, disk.block) {
					return nil, vhdError("invalid discarded child extent")
				}
			case 6, 7:
				if state == 7 && parent == nil || !addExtent(offset, disk.block) {
					return nil, vhdError("invalid payload extent")
				}
				partial = partial || state == 7
			default:
				return nil, vhdError("unsupported payload state")
			}
		}
		if parent != nil || chunk+1 < chunks {
			if position >= uint64(len(disk.bat))/8 {
				return nil, vhdError("short bitmap BAT")
			}
			entry := disk.batEntry(position)
			position++
			if entry != 0 || partial {
				if parent == nil || entry&uint64(mib-1) != 6 || !addExtent(entry&^uint64(mib-1), mib) {
					return nil, vhdError("invalid sector bitmap extent")
				}
			}
		}
	}
	if !allZero(disk.bat[position*8:]) || !disjoint(ranges) {
		return nil, vhdError("overlapping extents or nonzero BAT padding")
	}
	return disk, nil
}

func disjoint(extents []extent) bool {
	slices.SortFunc(extents, func(left, right extent) int {
		if left.start < right.start {
			return -1
		}
		if left.start > right.start {
			return 1
		}
		return 0
	})
	for index := 1; index < len(extents); index++ {
		if extents[index-1].end > extents[index].start {
			return false
		}
	}
	return true
}

func parentLocator(data []byte) (vhdx.GUID, error) {
	var linkage vhdx.GUID
	if len(data) < 20 || vhdx.GUID(data[:16]) != vhdx.ParentLocatorTypeVHDX || le.Uint16(data[16:]) != 0 {
		return linkage, vhdError("unsupported parent locator")
	}
	count := int(le.Uint16(data[18:]))
	if count < 2 || count > 3 || 20+count*12 > len(data) {
		return linkage, vhdError("invalid parent locator dimensions")
	}
	var spans []extent
	entries := map[string]string{}
	for index := range count {
		entry := data[20+index*12:]
		var values [2]string
		for field := range values {
			start, span := uint64(le.Uint32(entry[field*4:])), uint64(le.Uint16(entry[8+field*2:]))
			if start < uint64(20+count*12) || span == 0 || span%2 != 0 || start+span > uint64(len(data)) {
				return linkage, vhdError("invalid parent locator string")
			}
			spans = append(spans, extent{start, start + span})
			text := make([]byte, span/2)
			for pos := range text {
				code := le.Uint16(data[start+uint64(2*pos):])
				if code < 32 || code > 126 {
					return linkage, vhdError("non-ASCII parent locator")
				}
				text[pos] = byte(code)
			}
			values[field] = string(text)
		}
		if _, exists := entries[values[0]]; exists {
			return linkage, vhdError("duplicate parent locator key")
		}
		entries[values[0]] = values[1]
	}
	relative := strings.ToLower(entries[vhdx.ParentKeyRelativePath])
	if !disjoint(spans) || relative != V0Filename && relative != `.\`+V0Filename {
		return linkage, vhdError("parent must be sibling base.vhdx")
	}
	for key, value := range entries {
		switch key {
		case vhdx.ParentKeyRelativePath, vhdx.ParentKeyLinkage:
		case vhdx.ParentKeyAbsoluteWin32Path:
			value = strings.ToLower(value)
			factoryBase := strings.TrimSuffix(cachelayout.FactoryActive, "active.vhdx") + "base.vhdx"
			if len(value) < 2 || value[0] < 'a' || value[0] > 'z' || value[1:] != `:\cloudos\boot\base.vhdx` && !strings.EqualFold(value[1:], ":"+factoryBase) {
				return linkage, vhdError("external parent fallback forbidden")
			}
		default:
			return linkage, vhdError("unsupported parent locator key")
		}
	}
	linkage, err := vhdx.ParseGUID(entries[vhdx.ParentKeyLinkage])
	if err != nil || linkage.IsZero() {
		return linkage, vhdError("invalid parent linkage GUID")
	}
	return linkage, nil
}

func (disk *vhdDisk) batEntry(index uint64) uint64 { return le.Uint64(disk.bat[index*8:]) }

func (disk *vhdDisk) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 || uint64(offset) > disk.size {
		return 0, io.EOF
	}
	length := min(uint64(len(data)), disk.size-uint64(offset))
	for done := uint64(0); done < length; {
		position := uint64(offset) + done
		block, within := position/disk.block, position%disk.block
		entry := disk.batEntry(block + block/disk.ratio)
		span := min(length-done, disk.block-within)
		state := entry & 7
		if state == 7 {
			span = min(span, disk.sector-within%disk.sector)
			bit := (block%disk.ratio*disk.block + within) / disk.sector
			bitmap := disk.batEntry((block/disk.ratio+1)*(disk.ratio+1)-1) &^ uint64(mib-1)
			var flag [1]byte
			if err := readAt(disk.file, flag[:], int64(bitmap+bit/8)); err != nil {
				return int(done), err
			}
			if flag[0]&(1<<(bit%8)) == 0 {
				state = 0
			}
		}
		out := data[done : done+span]
		if state == 1 || state == 3 {
			return int(done), vhdError("cannot read discarded sectors as Windows metadata")
		}
		if state == 2 || state == 0 && disk.parent == nil {
			clear(out)
		} else if state == 0 {
			if err := readAt(disk.parent, out, int64(position)); err != nil {
				return int(done), err
			}
		} else if err := readAt(disk.file, out, int64(entry&^uint64(mib-1)+within)); err != nil {
			return int(done), err
		}
		done += span
	}
	if length != uint64(len(data)) {
		return int(length), io.EOF
	}
	return int(length), nil
}

func windowsLayout(disk *vhdDisk) ([]byte, error) {
	last := disk.size/disk.sector - 1
	var mbr [512]byte
	if err := readAt(disk, mbr[:], 0); err != nil {
		return nil, err
	}
	protective := uint64(le.Uint32(mbr[458:]))
	if le.Uint16(mbr[510:]) != 0xaa55 || mbr[446] != 0 || mbr[450] != 0xee || le.Uint32(mbr[454:]) != 1 ||
		(protective != 0xffffffff && protective != last) || !allZero(mbr[462:510]) {
		return nil, vhdError("missing protective GPT MBR")
	}
	type table struct {
		id          vhdx.GUID
		first, last uint64
		entries     []byte
	}
	readTable := func(current, alternate uint64) (table, error) {
		header := make([]byte, disk.sector)
		if err := readAt(disk, header, int64(current*disk.sector)); err != nil {
			return table{}, err
		}
		checksum := le.Uint32(header[16:])
		clear(header[16:20])
		if string(header[:8]) != "EFI PART" || le.Uint32(header[8:]) != 0x10000 || le.Uint32(header[12:]) != 92 ||
			crc32.ChecksumIEEE(header[:92]) != checksum || le.Uint64(header[24:]) != current || le.Uint64(header[32:]) != alternate {
			return table{}, vhdError("invalid GPT header")
		}
		first, end, entries := le.Uint64(header[40:]), le.Uint64(header[48:]), le.Uint64(header[72:])
		count := uint64(le.Uint32(header[80:]))
		id := vhdx.GUID(header[56:72])
		if count < 128 || count > 1024 || le.Uint32(header[84:]) != 128 || first < 2 || first > end || end >= last || id.IsZero() {
			return table{}, vhdError("invalid GPT dimensions")
		}
		span := ceilDiv(count*128, disk.sector)
		if current == 1 && (entries < 2 || entries >= first || span > first-entries) ||
			current != 1 && (entries <= end || entries >= last || span > last-entries) {
			return table{}, vhdError("invalid GPT table location")
		}
		data := make([]byte, count*128)
		if err := readAt(disk, data, int64(entries*disk.sector)); err != nil {
			return table{}, err
		}
		if crc32.ChecksumIEEE(data) != le.Uint32(header[88:]) {
			return table{}, vhdError("invalid GPT table checksum")
		}
		return table{id, first, end, data}, nil
	}
	primary, err := readTable(1, last)
	if err != nil {
		return nil, err
	}
	backup, err := readTable(last, 1)
	if err != nil {
		return nil, err
	}
	if primary.id != backup.id || primary.first != backup.first || primary.last != backup.last || !bytes.Equal(primary.entries, backup.entries) ||
		vhdx.GUID(primary.entries[:16]) != msrID || vhdx.GUID(primary.entries[128:144]) != basicID || !allZero(primary.entries[256:]) {
		return nil, vhdError("expected matching MSR + Windows basic-data GPT")
	}
	firstID, secondID := vhdx.GUID(primary.entries[16:32]), vhdx.GUID(primary.entries[144:160])
	msrStart, msrEnd := le.Uint64(primary.entries[32:]), le.Uint64(primary.entries[40:])
	ntfsStart, ntfsEnd := le.Uint64(primary.entries[160:]), le.Uint64(primary.entries[168:])
	if firstID.IsZero() || secondID.IsZero() || firstID == secondID || firstID == primary.id || secondID == primary.id ||
		msrStart < primary.first || msrStart > msrEnd || msrEnd >= ntfsStart || ntfsStart > ntfsEnd || ntfsEnd > primary.last {
		return nil, vhdError("invalid Windows GPT partitions")
	}
	var boot [512]byte
	if err := readAt(disk, boot[:], int64(ntfsStart*disk.sector)); err != nil {
		return nil, err
	}
	sectors, serial := le.Uint64(boot[40:]), le.Uint64(boot[72:])
	if string(boot[3:11]) != "NTFS    " || uint64(le.Uint16(boot[11:])) != disk.sector || le.Uint16(boot[510:]) != 0xaa55 ||
		sectors == 0 || sectors > ntfsEnd-ntfsStart+1 || serial == 0 {
		return nil, vhdError("invalid Windows NTFS boot sector")
	}
	identity := append(bytes.Clone(primary.id[:]), primary.entries[:256]...)
	return append(identity, boot[72:80]...), nil
}

package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/bits"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	maxVirtualSize   = 64 << 40
	maxTemplate      = 32 * mib
	batOffsetMask    = ^uint64(mib - 1)
	quickImageBytes  = 72 * mib
	quickActiveBytes = 32 * mib
)

type extent struct{ start, end uint64 }

var imageNames = [...]string{baseName, activeName, blankName}

type chainSource struct {
	Reader io.ReaderAt
	Size   int64
}

type factoryChain struct {
	disks  [3]*diskImage
	images [3]sealedImage
}

type boundedReaderAt struct {
	ctx       context.Context
	reader    io.ReaderAt
	mu        sync.Mutex
	remaining int64
	exhausted atomic.Bool
}

func (reader *boundedReaderAt) ReadAt(target []byte, offset int64) (int, error) {
	if err := reader.reserve(len(target)); err != nil {
		return 0, err
	}
	return reader.reader.ReadAt(target, offset)
}

func (reader *boundedReaderAt) reserve(length int) error {
	if err := reader.ctx.Err(); err != nil {
		return err
	}
	reader.mu.Lock()
	defer reader.mu.Unlock()
	if reader.exhausted.Load() || int64(length) > reader.remaining {
		reader.exhausted.Store(true)
		return maintenanceError(errors.New("bounded verification read budget exceeded"))
	}
	reader.remaining -= int64(length)
	return nil
}

type fingerprintReader struct {
	io.ReaderAt
	io.Writer
}

func (reader fingerprintReader) ReadAt(target []byte, offset int64) (int, error) {
	count, err := reader.ReaderAt.ReadAt(target, offset)
	if err == nil {
		var span [16]byte
		le.PutUint64(span[:], uint64(offset))
		le.PutUint64(span[8:], uint64(count))
		_, _ = reader.Writer.Write(span[:])
		_, _ = reader.Writer.Write(target[:count])
	}
	return count, err
}

func readFactoryChain(ctx context.Context, files [3]chainSource, seal *sealRecord, template bool) (factoryChain, error) {
	return readFactoryMembers(ctx, files, seal, template, true)
}

func readAdoptedSealChain(ctx context.Context, files [3]chainSource, versions []versionSource) (factoryChain, error) {
	chain, err := readFactoryMembers(ctx, files, nil, true, false)
	if err != nil {
		return factoryChain{}, err
	}
	layers := append([]versionSource{{baseName, files[0]}}, versions...)
	_, chain.disks[1], _, err = readVersionChain(ctx, layers, nil, versionSource{activeName, files[1]})
	return chain, err
}

func readFactoryMembers(ctx context.Context, files [3]chainSource, seal *sealRecord, template, directActive bool) (factoryChain, error) {
	var chain factoryChain
	var base *vhdx.Info
	for index, file := range files {
		if index == 1 && !directActive {
			continue
		}
		if index == 2 && !template {
			break
		}
		if file.Reader == nil {
			return chain, fmt.Errorf("missing %s", imageNames[index])
		}
		reader := &boundedReaderAt{ctx: ctx, reader: file.Reader, remaining: quickImageBytes}
		var source io.ReaderAt = reader
		digest := sha256.New()
		if index != 1 {
			source = fingerprintReader{reader, digest}
		}
		info, err := readEnvelope(source, file.Size)
		if err == nil && index > 0 {
			err = checkLineage(base, info)
		}
		if err != nil {
			return chain, fmt.Errorf("%s: %w", imageNames[index], err)
		}
		chain.disks[index], err = loadDiskImage(source, info, chain.disks[0], index == 2)
		if err != nil {
			return chain, fmt.Errorf("%s: %w", imageNames[index], err)
		}
		if seal == nil {
			chain.disks[index].reader = file.Reader
		} else {
			chain.disks[index].reader = &boundedReaderAt{ctx: ctx, reader: file.Reader, remaining: quickActiveBytes}
		}
		if index == 0 {
			base = info
		}
		if index != 1 {
			image := sealedImage{VirtualDisk: info.VirtualDiskID.String(), FileWrite: info.FileWriteGUID.String(), DataWrite: info.DataWriteGUID.String()}
			copy(image.Metadata[:], digest.Sum(nil))
			if seal != nil {
				if err := seal.Images[index/2].matchImage(image); err != nil {
					return chain, fmt.Errorf("%s: %w", imageNames[index], err)
				}
			}
			chain.images[index] = image
		}
	}
	return chain, nil
}

func (chain factoryChain) exhaustedActiveBudget() bool {
	for _, image := range chain.disks[:2] {
		if reader, ok := image.reader.(*boundedReaderAt); ok && reader.exhausted.Load() {
			return true
		}
	}
	return false
}

func windowsVolume(image *diskImage) (partition, [32]byte, error) {
	var empty [32]byte
	table, err := readGPT(image, image.size, image.sector)
	if err != nil {
		return partition{}, empty, err
	}
	if err := validatePartitionTypes(table, msrType, basicType); err != nil {
		return partition{}, empty, err
	}
	part := table.parts[1]
	var boot [512]byte
	if err := readAt(image, boot[:], part.first*image.sector); err != nil {
		return part, empty, err
	}
	if err := sameInnerNTFS(boot[:], boot[:], image.sector, part.count); err != nil {
		return part, empty, err
	}
	identity := append([]byte(nil), table.id[:]...)
	for _, part := range table.parts {
		identity = append(identity, part.id[:]...)
		identity = append(identity, part.kind[:]...)
		identity = le.AppendUint64(identity, part.first)
		identity = le.AppendUint64(identity, part.count)
	}
	identity = append(identity, boot[40:48]...)
	identity = append(identity, boot[72:80]...)
	return part, sumBytes(identity), nil
}

type diskImage struct {
	reader                     io.ReaderAt
	size, block, sector, ratio uint64
	bat                        []uint64
	parent                     *diskImage
	fixed                      bool
	viewBudget                 *boundedReaderAt
	discardProof               *ntfsDiscardProof
}

func sumBytes(data []byte) [sha256.Size]byte {
	return sha256.Sum256(data)
}

type contextualReader struct {
	ctx context.Context
	in  io.Reader
}

func (reader contextualReader) Read(target []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.in.Read(target)
}

func verifyDigest(ctx context.Context, reader io.ReaderAt, size int64, expected [sha256.Size]byte) error {
	if size <= 0 {
		return errors.New("invalid sealed file size")
	}
	digest := sha256.New()
	count, err := io.CopyBuffer(digest, contextualReader{ctx, io.NewSectionReader(reader, 0, size)}, make([]byte, 4*mib))
	if err != nil {
		return err
	}
	if count != size || !bytes.Equal(digest.Sum(nil), expected[:]) {
		return errors.New("full-file SHA-256 does not match the factory profile")
	}
	return ctx.Err()
}

func checkLineage(base, child *vhdx.Info) error {
	if !child.HasParent || child.LeaveBlocksAllocated || child.Parent == nil || child.HasPendingLog() || child.Parent.LocatorType != vhdx.ParentLocatorTypeVHDX ||
		child.VirtualDiskSize != base.VirtualDiskSize || child.VirtualDiskID != base.VirtualDiskID ||
		child.LogicalSectorSize != base.LogicalSectorSize || child.PhysicalSectorSize != base.PhysicalSectorSize {
		return errors.New("child geometry, virtual disk ID or log does not match the sealed base")
	}
	linkage, err := child.Parent.Linkage()
	if err != nil || linkage != base.DataWriteGUID {
		return errors.New("child parent_linkage does not match base DataWriteGuid")
	}
	entries := child.Parent.Entries
	rel := strings.ToLower(entries[vhdx.ParentKeyRelativePath])
	if rel != baseName && rel != `.\`+baseName {
		return errors.New("child must locate the same-directory base.vhdx")
	}
	for key, value := range entries {
		switch key {
		case vhdx.ParentKeyLinkage, vhdx.ParentKeyRelativePath:
		case vhdx.ParentKeyAbsoluteWin32Path:
			if !factoryAbsoluteLocator(value, baseName) {
				return errors.New("child contains an unexpected absolute fallback parent path")
			}
		case vhdx.ParentKeyLinkage2:
			if id, err := vhdx.ParseGUID(value); err != nil || (!id.IsZero() && id != base.DataWriteGUID) {
				return errors.New("child contains an unexpected secondary parent_linkage2")
			}
		case vhdx.ParentKeyVolumePath:
			if !factoryVolumeLocator(value, baseName) {
				return errors.New("child contains an unexpected volume fallback parent path")
			}
		default:
			return fmt.Errorf("unsupported VHDX parent locator %q", key)
		}
	}
	return nil
}

var (
	batRegionID      = mustDiskGUID("2DC27766-F623-4200-9D64-115E9BFD4A08")
	metadataRegionID = mustDiskGUID("8B7CA206-4790-4B9A-B8FE-575F050F886E")
	fileParamsID     = mustDiskGUID("CAA16737-FA36-4D43-B3B6-33F0AA44E76B")
	virtualSizeID    = mustDiskGUID("2FA54224-CD1B-4876-B211-5DBED83BF4B8")
	virtualID        = mustDiskGUID("BECA12AB-B2E6-4523-93EF-C309E000C746")
	logicalSectorID  = mustDiskGUID("8141BF1D-A96F-4709-BA47-F233A8FAAB5F")
	physicalSectorID = mustDiskGUID("CDA348C7-445D-4471-9CC9-E9885251C556")
	parentLocatorID  = mustDiskGUID("A8D35F2D-B30B-454D-ABF7-D3D84834AB0C")
	crc32c           = crc32.MakeTable(crc32.Castagnoli)
)

func mustDiskGUID(value string) vhdx.GUID {
	result, err := vhdx.ParseGUID(value)
	if err != nil {
		panic(err)
	}
	return result
}

func crc32cValid(data []byte) bool {
	expected := le.Uint32(data[4:])
	clear(data[4:8])
	actual := crc32.Checksum(data, crc32c)
	le.PutUint32(data[4:], expected)
	return expected == actual
}

func verifyEnvelope(file io.ReaderAt, size int64) error {
	_, err := readEnvelope(file, size)
	return err
}

func readEnvelope(file io.ReaderAt, size int64) (*vhdx.Info, error) {
	if size < 4*mib || size > maxVirtualSize+maxVirtualSize/64 || size%512 != 0 {
		return nil, errors.New("VHDX file size is outside supported bounds")
	}
	var signature [8]byte
	if err := readAt(file, signature[:], 0); err != nil || string(signature[:]) != "vhdxfile" {
		return nil, errors.New("invalid VHDX file signature")
	}
	var headers [2][]byte
	for index := range headers {
		header := make([]byte, 4096)
		if err := readAt(file, header, uint64(index+1)*64<<10); err != nil {
			return nil, err
		}
		if string(header[:4]) != "head" || !crc32cValid(header) || le.Uint16(header[64:]) != 0 || le.Uint16(header[66:]) != 1 {
			return nil, errors.New("invalid or unsupported VHDX redundant header")
		}
		headers[index] = header
	}
	firstSeq, secondSeq := le.Uint64(headers[0][8:]), le.Uint64(headers[1][8:])
	if firstSeq == secondSeq && !bytes.Equal(headers[0], headers[1]) {
		return nil, errors.New("ambiguous equal-sequence VHDX headers")
	}
	header := headers[0]
	if secondSeq > firstSeq {
		header = headers[1]
	}
	info := &vhdx.Info{FileSize: size, HeaderSequence: le.Uint64(header[8:]), FileWriteGUID: vhdx.GUID(header[16:32]),
		DataWriteGUID: vhdx.GUID(header[32:48]), LogGUID: vhdx.GUID(header[48:64]), LogLength: le.Uint32(header[68:]), LogOffset: le.Uint64(header[72:])}
	var regions [2][]byte
	for index := range regions {
		regions[index] = make([]byte, 64<<10)
		if err := readAt(file, regions[index], uint64(index+3)*64<<10); err != nil {
			return nil, err
		}
		if string(regions[index][:4]) != "regi" || !crc32cValid(regions[index]) {
			return nil, errors.New("invalid redundant VHDX region table")
		}
	}
	region := regions[0]
	if !bytes.Equal(region, regions[1]) || le.Uint32(region[8:]) != 2 || le.Uint32(region[12:]) != 0 {
		return nil, errors.New("ambiguous or unsupported VHDX regions")
	}
	seen := map[vhdx.GUID]bool{}
	for _, offset := range []int{16, 48} {
		entry := region[offset : offset+32]
		id, start, length := vhdx.GUID(entry[:16]), le.Uint64(entry[16:]), uint64(le.Uint32(entry[24:]))
		if seen[id] || start < mib || start%mib != 0 || length < mib || length%mib != 0 || length > 64*mib ||
			start > uint64(size) || length > uint64(size)-start || le.Uint32(entry[28:])&^uint32(1) != 0 {
			return nil, errors.New("invalid VHDX region entry")
		}
		seen[id] = true
		switch id {
		case metadataRegionID:
			if length > 8*mib {
				return nil, errors.New("unsupported VHDX metadata region length")
			}
			info.MetadataOffset, info.MetadataLength = start, uint32(length)
		case batRegionID:
			info.BATOffset, info.BATLength = start, uint32(length)
		default:
			return nil, errors.New("unknown VHDX region")
		}
	}
	if err := readMetadataTable(file, info); err != nil {
		return nil, err
	}
	return info, nil
}

func readMetadataTable(file io.ReaderAt, info *vhdx.Info) error {
	const tableSize = 64 << 10
	table := make([]byte, tableSize)
	if err := readAt(file, table, info.MetadataOffset); err != nil {
		return err
	}
	count := int(le.Uint16(table[10:]))
	if string(table[:8]) != "metadata" || !allBytes(table[8:10], 0) || !allBytes(table[12:32], 0) || count < 5 || count > 6 {
		return errors.New("invalid or unsupported VHDX metadata table")
	}
	expected := map[vhdx.GUID]uint64{fileParamsID: 8, virtualSizeID: 8, virtualID: 16, logicalSectorID: 4, physicalSectorID: 4, parentLocatorID: 0}
	seen := map[vhdx.GUID]bool{}
	var ranges []extent
	for index := range count {
		entry := table[32+index*32 : 64+index*32]
		id := vhdx.GUID(entry[:16])
		start, length := uint64(le.Uint32(entry[16:])), uint64(le.Uint32(entry[20:]))
		want, supported := expected[id]
		if !supported || seen[id] || start < tableSize || length == 0 || start+length > uint64(info.MetadataLength) ||
			le.Uint32(entry[24:])&^uint32(7) != 0 || le.Uint32(entry[28:]) != 0 || (want != 0 && length != want) {
			return errors.New("invalid, duplicate or unsupported VHDX metadata item")
		}
		seen[id] = true
		ranges = append(ranges, extent{start, start + length})
		if id == parentLocatorID && (length < 20 || length > 8192) {
			return errors.New("unexpected VHDX parent locator length")
		}
		data := make([]byte, length)
		if err := readAt(file, data, info.MetadataOffset+start); err != nil {
			return err
		}
		switch id {
		case fileParamsID:
			flags := le.Uint32(data[4:])
			if flags&^uint32(3) != 0 {
				return errors.New("unknown VHDX file parameter flags")
			}
			info.BlockSize, info.LeaveBlocksAllocated, info.HasParent = le.Uint32(data), flags&1 != 0, flags&2 != 0
		case virtualSizeID:
			info.VirtualDiskSize = le.Uint64(data)
		case virtualID:
			info.VirtualDiskID = vhdx.GUID(data)
		case logicalSectorID:
			info.LogicalSectorSize = le.Uint32(data)
		case physicalSectorID:
			info.PhysicalSectorSize = le.Uint32(data)
		case parentLocatorID:
			if err := verifyLocatorEncoding(data); err != nil {
				return err
			}
			info.Parent = &vhdx.ParentLocator{LocatorType: vhdx.ParentLocatorTypeVHDX, Entries: map[string]string{}}
			for index := range int(le.Uint16(data[18:])) {
				entry := data[20+12*index:]
				text := func(field int) string {
					start, length := int(le.Uint32(entry[4*field:])), int(le.Uint16(entry[8+2*field:]))
					ascii := make([]byte, length/2)
					for index := range ascii {
						ascii[index] = data[start+index*2]
					}
					return string(ascii)
				}
				info.Parent.Entries[text(0)] = text(1)
			}
		}
	}
	for id, length := range expected {
		if length != 0 && !seen[id] {
			return errors.New("required VHDX metadata item is missing")
		}
	}
	if info.HasParent != (info.Parent != nil) || info.BlockSize < mib || info.BlockSize > 256*mib || bits.OnesCount32(info.BlockSize) != 1 ||
		(info.LogicalSectorSize != 512 && info.LogicalSectorSize != 4096) || (info.PhysicalSectorSize != 512 && info.PhysicalSectorSize != 4096) ||
		info.VirtualDiskSize == 0 || info.VirtualDiskSize%uint64(info.LogicalSectorSize) != 0 {
		return errors.New("invalid VHDX geometry or missing/unexpected parent locator")
	}
	return nonOverlapping(ranges)
}

func verifyLocatorEncoding(data []byte) error {
	count := int(le.Uint16(data[18:]))
	tableEnd := 20 + 12*count
	if vhdx.GUID(data[:16]) != vhdx.ParentLocatorTypeVHDX || le.Uint16(data[16:]) != 0 || count < 2 || count > 5 || tableEnd > len(data) {
		return errors.New("unsupported VHDX parent locator structure")
	}
	seen := map[string]bool{}
	var ranges []extent
	for index := range count {
		entry := data[20+index*12 : 32+index*12]
		for part := range 2 {
			start, length := uint64(le.Uint32(entry[4*part:])), uint64(le.Uint16(entry[8+2*part:]))
			if start < uint64(tableEnd) || length == 0 || length%2 != 0 || start+length > uint64(len(data)) {
				return errors.New("invalid VHDX parent locator string range")
			}
			ranges = append(ranges, extent{start, start + length})
			text := data[start : start+length]
			for offset := 0; offset < len(text); offset += 2 {
				if text[offset+1] != 0 || text[offset] < 0x20 || text[offset] > 0x7e {
					return errors.New("unexpected character in VHDX parent locator")
				}
			}
			if part == 0 {
				key := string(text)
				if seen[key] {
					return errors.New("duplicate VHDX parent locator key")
				}
				seen[key] = true
			}
		}
	}
	return nonOverlapping(ranges)
}

func loadDiskImage(reader io.ReaderAt, info *vhdx.Info, parent *diskImage, blank bool) (*diskImage, error) {
	if info.HasPendingLog() || info.HasParent != (parent != nil) || info.FileSize < 4*mib || info.VirtualDiskSize > maxVirtualSize ||
		info.FileWriteGUID.IsZero() || info.DataWriteGUID.IsZero() || info.VirtualDiskID.IsZero() || (!info.HasParent && info.Parent != nil) ||
		info.PhysicalSectorSize < info.LogicalSectorSize || info.LogLength > 32*mib || info.BATLength > 64*mib {
		return nil, errors.New("unexpected VHDX identity, geometry, or pending VHDX log")
	}
	fileSize := uint64(info.FileSize)
	reserved := []extent{{0, mib}}
	var end uint64
	for _, item := range []struct{ offset, length uint64 }{
		{info.LogOffset, uint64(info.LogLength)}, {info.MetadataOffset, uint64(info.MetadataLength)}, {info.BATOffset, uint64(info.BATLength)},
	} {
		if item.offset < mib || item.offset%mib != 0 || item.length == 0 || item.length%mib != 0 || item.offset > fileSize || item.length > fileSize-item.offset {
			return nil, errors.New("VHDX metadata region is unaligned or out of bounds")
		}
		reserved = append(reserved, extent{item.offset, item.offset + item.length})
		end = max(end, item.offset+item.length)
	}
	bat := make([]byte, info.BATLength)
	if err := readAt(reader, bat, info.BATOffset); err != nil {
		return nil, err
	}
	if blank {
		if parent == nil || fileSize > maxTemplate || end != fileSize || !allBytes(bat, 0) {
			return nil, errors.New("blank is not a compact and fully unallocated differencing child")
		}
		log := make([]byte, info.LogLength)
		if err := readAt(reader, log, info.LogOffset); err != nil || !allBytes(log, 0) {
			return nil, errors.New("blank VHDX log region is not empty")
		}
	}
	block, sector := uint64(info.BlockSize), uint64(info.LogicalSectorSize)
	image := &diskImage{reader: reader, size: info.VirtualDiskSize, block: block, sector: sector, ratio: sector * (1 << 23) / block, parent: parent,
		bat: make([]uint64, len(bat)/8), fixed: info.LeaveBlocksAllocated}
	for index := range image.bat {
		image.bat[index] = le.Uint64(bat[index*8:])
	}
	return image, validateBAT(image, fileSize, reserved)
}

// validateBAT accepts every state a differencing child may carry. A parentless
// base is restricted to FullyPresent when it is fixed (LeaveBlocksAllocated)
// and to NotPresent, Zero or FullyPresent when it is a dynamic (sparse) base;
// absent base blocks read as zero.
func validateBAT(image *diskImage, fileSize uint64, reserved []extent) error {
	blocks := (image.size + image.block - 1) / image.block
	chunks := (blocks + image.ratio - 1) / image.ratio
	used := blocks + chunks - 1
	if image.parent != nil {
		used = chunks * (image.ratio + 1)
	}
	if used > uint64(len(image.bat)) {
		return errors.New("short VHDX BAT region")
	}
	ranges := slices.Clone(reserved)
	add := func(offset, length uint64) error {
		if offset < mib || offset > fileSize || length > fileSize-offset {
			return errors.New("allocated VHDX extent exceeds the file")
		}
		ranges = append(ranges, extent{offset, offset + length})
		return nil
	}
	var cursor uint64
	for chunk := range chunks {
		blockIndex := chunk * image.ratio
		count := min(image.ratio, blocks-blockIndex)
		if image.parent != nil {
			count = image.ratio
		}
		partial := false
		for index := range count {
			entry := image.bat[cursor]
			cursor++
			state, offset := entry&7, entry&batOffsetMask
			if entry&^(batOffsetMask|7) != 0 || (blockIndex+index >= blocks && entry != 0) ||
				(image.parent == nil && image.fixed && state != vhdx.PayloadBlockFullyPresent) ||
				(image.parent == nil && state != vhdx.PayloadBlockFullyPresent && state != vhdx.PayloadBlockNotPresent && state != vhdx.PayloadBlockZero) {
				return errors.New("unexpected/reserved VHDX payload BAT entry")
			}
			switch state {
			case vhdx.PayloadBlockNotPresent, vhdx.PayloadBlockZero:
				if offset != 0 {
					return errors.New("offset on unallocated or zero BAT entry")
				}
			case vhdx.PayloadBlockUndefined, vhdx.PayloadBlockUnmapped:
				if offset != 0 {
					if err := add(offset, image.block); err != nil {
						return err
					}
				}
			case vhdx.PayloadBlockPartiallyPresent:
				partial = true
				fallthrough
			case vhdx.PayloadBlockFullyPresent:
				if err := add(offset, image.block); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported VHDX payload BAT state %d", state)
			}
		}
		if image.parent != nil || chunk+1 < chunks {
			entry := image.bat[cursor]
			cursor++
			if image.parent != nil && entry&^batOffsetMask == vhdx.SectorBitmapBlockPresent {
				if err := add(entry&batOffsetMask, mib); err != nil {
					return err
				}
			} else if entry != 0 || partial {
				return errors.New("VHDX chunk has inconsistent sector bitmap state")
			}
		}
	}
	for _, entry := range image.bat[cursor:] {
		if entry != 0 {
			return errors.New("nonzero VHDX BAT padding")
		}
	}
	return nonOverlapping(ranges)
}

func nonOverlapping(ranges []extent) error {
	slices.SortFunc(ranges, func(left, right extent) int {
		if left.start < right.start {
			return -1
		}
		if left.start > right.start {
			return 1
		}
		return 0
	})
	for index := 1; index < len(ranges); index++ {
		if ranges[index].start < ranges[index-1].end {
			return errors.New("overlapping VHDX extents")
		}
	}
	return nil
}

func (image *diskImage) ReadAt(output []byte, offset int64) (int, error) {
	if image.viewBudget != nil {
		if err := image.viewBudget.reserve(len(output)); err != nil {
			return 0, err
		}
	}
	return image.readAt(output, offset)
}

func (image *diskImage) readAt(output []byte, offset int64) (int, error) {
	if offset < 0 || uint64(offset) > image.size {
		return 0, io.EOF
	}
	limit := min(uint64(len(output)), image.size-uint64(offset))
	var done uint64
	for done < limit {
		position := uint64(offset) + done
		block, within := position/image.block, position%image.block
		entry := image.bat[block+block/image.ratio]
		count := min(limit-done, image.block-within)
		address := (entry & batOffsetMask) + within
		inherited := false
		switch state := entry & 7; state {
		case vhdx.PayloadBlockZero:
			clear(output[done : done+count])
			done += count
			continue
		case vhdx.PayloadBlockUndefined, vhdx.PayloadBlockUnmapped:
			if image.discardProof.free(position, count) {
				clear(output[done : done+count])
				done += count
				continue
			}
			return int(done), fmt.Errorf("indeterminate VHDX payload state %d at virtual byte %#x", state, position)
		case vhdx.PayloadBlockNotPresent:
			if image.parent == nil {
				clear(output[done : done+count])
				done += count
				continue
			}
			inherited = true
		case vhdx.PayloadBlockPartiallyPresent:
			count = min(count, image.sector-within%image.sector)
			bit := (block%image.ratio*image.block + within) / image.sector
			bitmap := image.bat[(block/image.ratio+1)*(image.ratio+1)-1] & batOffsetMask
			var value [1]byte
			if err := readAt(image.reader, value[:], bitmap+bit/8); err != nil {
				return int(done), err
			}
			inherited = value[0]&(1<<(bit%8)) == 0
		case vhdx.PayloadBlockFullyPresent:
		default:
			return int(done), errors.New("invalid VHDX sector state")
		}
		var read int
		var err error
		if inherited {
			read, err = image.parent.readAt(output[done:done+count], int64(position))
		} else {
			read, err = image.reader.ReadAt(output[done:done+count], int64(address))
		}
		done += uint64(read)
		if err != nil {
			return int(done), err
		}
		if uint64(read) != count {
			return int(done), io.ErrUnexpectedEOF
		}
	}
	if limit != uint64(len(output)) {
		return int(done), io.EOF
	}
	return int(done), nil
}

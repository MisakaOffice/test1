// Package vhdx reads VHDX metadata and creates dynamic or differencing VHDX
// files according to the MS-VHDX specification.
//
// qemu-img can write fixed and dynamic VHDX files but cannot create differencing ones.
// CloudOS needs differencing children to implement instant restore for
// Windows native VHDX boot, so this package creates them directly.
package vhdx

import (
	"encoding/binary"
	"hash/crc32"
	"unicode/utf16"
)

const (
	KiB = 1024
	MiB = 1024 * KiB

	header1Offset      = 64 * KiB
	header2Offset      = 128 * KiB
	regionTable1Offset = 192 * KiB
	regionTable2Offset = 256 * KiB

	headerSize        = 4 * KiB
	regionTableSize   = 64 * KiB
	metadataTableSize = 64 * KiB
	maxTableEntries   = 2047

	minBlockSize = 1 * MiB
	maxBlockSize = 256 * MiB

	// DefaultDynamicBlockSize matches Windows and qemu-img defaults for dynamic disks.
	DefaultDynamicBlockSize = 32 * MiB
	// DefaultDifferencingBlockSize matches what Windows uses for differencing disks.
	DefaultDifferencingBlockSize = 2 * MiB

	sectorsPerBitmapBlock = 1 << 23

	metadataFlagIsUser        = 1 << 0
	metadataFlagIsVirtualDisk = 1 << 1
	metadataFlagIsRequired    = 1 << 2

	fileParamLeaveBlocksAllocated = 1 << 0
	fileParamHasParent            = 1 << 1
)

// BAT entry states (low 3 bits of a BAT entry).
const (
	PayloadBlockNotPresent       = 0
	PayloadBlockUndefined        = 1
	PayloadBlockZero             = 2
	PayloadBlockUnmapped         = 3
	PayloadBlockFullyPresent     = 6
	PayloadBlockPartiallyPresent = 7
	SectorBitmapBlockNotPresent  = 0
	SectorBitmapBlockPresent     = 6
)

var (
	signatureFile     = []byte("vhdxfile")
	signatureHeader   = []byte("head")
	signatureRegion   = []byte("regi")
	signatureMetadata = []byte("metadata")

	regionBAT      = mustGUID("2DC27766-F623-4200-9D64-115E9BFD4A08")
	regionMetadata = mustGUID("8B7CA206-4790-4B9A-B8FE-575F050F886E")

	metaFileParameters     = mustGUID("CAA16737-FA36-4D43-B3B6-33F0AA44E76B")
	metaVirtualDiskSize    = mustGUID("2FA54224-CD1B-4876-B211-5DBED83BF4B8")
	metaPage83Data         = mustGUID("BECA12AB-B2E6-4523-93EF-C309E000C746")
	metaLogicalSectorSize  = mustGUID("8141BF1D-A96F-4709-BA47-F233A8FAAB5F")
	metaPhysicalSectorSize = mustGUID("CDA348C7-445D-4471-9CC9-E9885251C556")
	metaParentLocator      = mustGUID("A8D35F2D-B30B-454D-ABF7-D3D84834AB0C")

	// ParentLocatorTypeVHDX identifies a VHDX parent locator.
	ParentLocatorTypeVHDX = mustGUID("B04AEFB7-D19E-4A81-B789-25B8E9445913")

	castagnoli = crc32.MakeTable(crc32.Castagnoli)
)

// Well-known parent locator keys.
const (
	ParentKeyLinkage           = "parent_linkage"
	ParentKeyLinkage2          = "parent_linkage2"
	ParentKeyRelativePath      = "relative_path"
	ParentKeyVolumePath        = "volume_path"
	ParentKeyAbsoluteWin32Path = "absolute_win32_path"
)

// checksumAt computes CRC-32C over buf with the 4-byte checksum field at
// checksumOffset treated as zero.
func checksumAt(buf []byte, checksumOffset int) uint32 {
	saved := binary.LittleEndian.Uint32(buf[checksumOffset:])
	binary.LittleEndian.PutUint32(buf[checksumOffset:], 0)
	sum := crc32.Checksum(buf, castagnoli)
	binary.LittleEndian.PutUint32(buf[checksumOffset:], saved)
	return sum
}

func encodeUTF16(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:], u)
	}
	return out
}

func decodeUTF16(b []byte) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u := binary.LittleEndian.Uint16(b[i:])
		if u == 0 {
			break
		}
		units = append(units, u)
	}
	return string(utf16.Decode(units))
}

func isPowerOfTwo(v uint64) bool {
	return v != 0 && v&(v-1) == 0
}

func ceilDiv(a, b uint64) uint64 {
	return (a + b - 1) / b
}

func alignUp(v, align uint64) uint64 {
	return ceilDiv(v, align) * align
}

// chunkRatio is the number of payload blocks covered by one sector bitmap block.
func chunkRatio(logicalSectorSize, blockSize uint32) uint64 {
	return uint64(sectorsPerBitmapBlock) * uint64(logicalSectorSize) / uint64(blockSize)
}

// batEntryCount returns the total number of BAT entries, including the
// interleaved sector bitmap entries.
func batEntryCount(virtualDiskSize uint64, logicalSectorSize, blockSize uint32, hasParent bool) uint64 {
	ratio := chunkRatio(logicalSectorSize, blockSize)
	dataBlocks := ceilDiv(virtualDiskSize, uint64(blockSize))
	if hasParent {
		return ceilDiv(dataBlocks, ratio) * (ratio + 1)
	}
	return dataBlocks + (dataBlocks-1)/ratio
}

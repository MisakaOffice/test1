package layerboot

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"strings"
	"unicode/utf16"
)

const (
	sectorSize     = 512
	partitionLBA   = 2048
	volumeSectors  = 16384
	reserved       = 512
	fatSectors     = 64
	rootEntries    = 128
	rootSector     = reserved + 2*fatSectors
	dataSector     = rootSector + rootEntries*32/sectorSize
	gptEntryCount  = 128
	gptEntrySize   = 128
	gptTableBlocks = gptEntryCount * gptEntrySize / sectorSize
)

type diskGUID [16]byte

var (
	outerVolume   = diskGUID{4, 3, 2, 1, 6, 5, 8, 7, 9, 10, 11, 12, 13, 14, 15, 16}
	outerESP      = diskGUID{0x19, 0x32, 0x64, 0x08, 0x91, 0x27, 0x16, 0x55, 1, 2, 3, 4, 5, 6, 7, 8}
	innerVolume   = diskGUID{0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10, 8, 7, 6, 5, 4, 3, 2, 1}
	unknownVolume = diskGUID{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 6, 8, 1, 2, 3, 4, 5, 6, 7, 8}
	espType       = diskGUID{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}
	dataType      = diskGUID{0xa2, 0xa0, 0xd0, 0xeb, 0xe5, 0xb9, 0x33, 0x44, 0x87, 0xc0, 0x68, 0xb6, 0xb7, 0x26, 0x99, 0xc7}
	markerOffsets = [3]int{1 * sectorSize, 129 * sectorSize, 257 * sectorSize}
)

func (guid diskGUID) String() string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(guid[:]), binary.LittleEndian.Uint16(guid[4:]), binary.LittleEndian.Uint16(guid[6:]), guid[8:10], guid[10:])
}

type diskFile struct {
	path string
	data []byte
}

type probePartition struct {
	kind, id diskGUID
	files    []diskFile
}

func makeProbeDisk(partitions ...probePartition) ([]byte, error) {
	if len(partitions) == 0 || len(partitions) > 2 {
		return nil, fmt.Errorf("expected one or two fixture partitions")
	}
	lastSector := partitionLBA + len(partitions)*volumeSectors + gptTableBlocks
	disk := make([]byte, (lastSector+1)*sectorSize)
	mb := disk[:sectorSize]
	mb[447], mb[448], mb[450], mb[451], mb[452], mb[453] = 0, 2, 0xee, 0xff, 0xff, 0xff
	binary.LittleEndian.PutUint32(mb[454:], 1)
	binary.LittleEndian.PutUint32(mb[458:], uint32(lastSector))
	mb[510], mb[511] = 0x55, 0xaa
	entries := disk[2*sectorSize : (2+gptTableBlocks)*sectorSize]
	for index, partition := range partitions {
		start := partitionLBA + index*volumeSectors
		entry := entries[index*gptEntrySize:][:gptEntrySize]
		copy(entry, partition.kind[:])
		copy(entry[16:], partition.id[:])
		binary.LittleEndian.PutUint64(entry[32:], uint64(start))
		binary.LittleEndian.PutUint64(entry[40:], uint64(start+volumeSectors-1))
		volume := disk[start*sectorSize:][:volumeSectors*sectorSize]
		if err := populateFAT16(volume, start, partition.files); err != nil {
			return nil, err
		}
	}
	backupEntries := lastSector - gptTableBlocks
	copy(disk[backupEntries*sectorSize:], entries)
	for _, locations := range [][3]int{{1, lastSector, 2}, {lastSector, 1, backupEntries}} {
		header := disk[locations[0]*sectorSize:][:sectorSize]
		copy(header, "EFI PART")
		binary.LittleEndian.PutUint32(header[8:], 0x10000)
		binary.LittleEndian.PutUint32(header[12:], 92)
		binary.LittleEndian.PutUint64(header[24:], uint64(locations[0]))
		binary.LittleEndian.PutUint64(header[32:], uint64(locations[1]))
		binary.LittleEndian.PutUint64(header[40:], 2+gptTableBlocks)
		binary.LittleEndian.PutUint64(header[48:], uint64(backupEntries-1))
		copy(header[56:], partitions[0].id[:])
		header[56] ^= 0x80
		binary.LittleEndian.PutUint64(header[72:], uint64(locations[2]))
		binary.LittleEndian.PutUint32(header[80:], gptEntryCount)
		binary.LittleEndian.PutUint32(header[84:], gptEntrySize)
		binary.LittleEndian.PutUint32(header[88:], crc32.ChecksumIEEE(entries))
		binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
	}
	return disk, nil
}

type fixtureDirectory struct {
	cluster uint16
	entries []byte
	used    int
}

func (dir *fixtureDirectory) add(entries []byte) error {
	if dir.used+len(entries)+32 > len(dir.entries) {
		return fmt.Errorf("fixture directory is full")
	}
	copy(dir.entries[dir.used:], entries)
	dir.used += len(entries)
	return nil
}

func populateFAT16(volume []byte, start int, files []diskFile) error {
	boot := volume[:sectorSize]
	copy(boot, "\xeb\x3c\x90CLOUDOS ")
	binary.LittleEndian.PutUint16(boot[11:], sectorSize)
	boot[13] = 1
	binary.LittleEndian.PutUint16(boot[14:], reserved)
	boot[16] = 2
	binary.LittleEndian.PutUint16(boot[17:], rootEntries)
	binary.LittleEndian.PutUint16(boot[19:], volumeSectors)
	boot[21] = 0xf8
	binary.LittleEndian.PutUint16(boot[22:], fatSectors)
	binary.LittleEndian.PutUint16(boot[24:], 63)
	binary.LittleEndian.PutUint16(boot[26:], 255)
	binary.LittleEndian.PutUint32(boot[28:], uint32(start))
	boot[36], boot[38] = 0x80, 0x29
	binary.LittleEndian.PutUint32(boot[39:], 0x4c415945)
	copy(boot[43:], "CLOUDOS QA FAT16   ")
	boot[510], boot[511] = 0x55, 0xaa
	fat := volume[reserved*sectorSize:][:fatSectors*sectorSize]
	copy(fat, "\xf8\xff\xff\xff")
	var next uint16 = 2
	allocate := func(size int) (uint16, []byte, error) {
		count := (size + sectorSize - 1) / sectorSize
		if count == 0 || int(next)+count-2 > volumeSectors-dataSector {
			return 0, nil, fmt.Errorf("invalid file allocation of %d bytes", size)
		}
		first := next
		for end := int(next) + count; int(next) < end; next++ {
			value := next + 1
			if int(value) == end {
				value = 0xffff
			}
			binary.LittleEndian.PutUint16(fat[int(next)*2:], value)
		}
		offset := (dataSector + int(first) - 2) * sectorSize
		return first, volume[offset:][:count*sectorSize], nil
	}
	root := &fixtureDirectory{entries: volume[rootSector*sectorSize:][:rootEntries*32]}
	dirs := map[string]*fixtureDirectory{"": root}
	seen := make(map[string]bool)
	for index, file := range files {
		parts := strings.Split(file.path, `\`)
		full := strings.ToUpper(file.path)
		if seen[full] {
			return fmt.Errorf("duplicate fixture file: %s", file.path)
		}
		seen[full] = true
		current, path := root, ""
		for _, part := range parts[:len(parts)-1] {
			path += `\` + part
			dir := dirs[path]
			if dir == nil {
				shortName, valid := shortFATName(part)
				if !valid {
					return fmt.Errorf("expected an 8.3 fixture directory name: %s", part)
				}
				cluster, contents, err := allocate(sectorSize)
				if err != nil {
					return err
				}
				dir = &fixtureDirectory{cluster: cluster, entries: contents}
				if err := dir.add(fatEntry(".          ", 0x10, cluster, 0)); err != nil {
					return err
				}
				if err := dir.add(fatEntry("..         ", 0x10, current.cluster, 0)); err != nil {
					return err
				}
				if err := current.add(fatEntry(shortName, 0x10, cluster, 0)); err != nil {
					return err
				}
				dirs[path] = dir
			}
			current = dir
		}
		cluster, contents, err := allocate(len(file.data))
		if err != nil {
			return err
		}
		copy(contents, file.data)
		name := parts[len(parts)-1]
		shortName, short := shortFATName(name)
		if !short {
			shortName = fmt.Sprintf("QA%06dBIN", index)
			if err := current.add(longFATName(name, shortName)); err != nil {
				return err
			}
		}
		if err := current.add(fatEntry(shortName, 0x20, cluster, len(file.data))); err != nil {
			return err
		}
	}
	copy(volume[(reserved+fatSectors)*sectorSize:], fat)
	return nil
}

func shortFATName(name string) (string, bool) {
	stem, extension, _ := strings.Cut(strings.ToUpper(name), ".")
	if stem == "" || len(stem) > 8 || len(extension) > 3 {
		return "", false
	}
	for _, char := range stem + extension {
		if !(char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-') {
			return "", false
		}
	}
	return fmt.Sprintf("%-8s%-3s", stem, extension), true
}

func fatEntry(name string, attr byte, cluster uint16, size int) []byte {
	entry := make([]byte, 32)
	copy(entry, name)
	entry[11] = attr
	binary.LittleEndian.PutUint16(entry[16:], 33)
	binary.LittleEndian.PutUint16(entry[18:], 33)
	binary.LittleEndian.PutUint16(entry[24:], 33)
	binary.LittleEndian.PutUint16(entry[26:], cluster)
	binary.LittleEndian.PutUint32(entry[28:], uint32(size))
	return entry
}

func longFATName(name, alias string) []byte {
	chars := utf16.Encode([]rune(name))
	count := (len(chars) + 12) / 13
	var checksum byte
	for _, char := range []byte(alias) {
		checksum = (checksum>>1 | checksum<<7) + char
	}
	entries := make([]byte, count*32)
	for row := range count {
		sequence := count - row
		entry := entries[row*32:][:32]
		entry[0], entry[11], entry[13] = byte(sequence), 0x0f, checksum
		if row == 0 {
			entry[0] |= 0x40
		}
		for index, field := range [...]int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30} {
			position := (sequence-1)*13 + index
			var char uint16 = 0xffff
			if position < len(chars) {
				char = chars[position]
			} else if position == len(chars) {
				char = 0
			}
			binary.LittleEndian.PutUint16(entry[field:], char)
		}
	}
	return entries
}

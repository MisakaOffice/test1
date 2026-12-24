package vhdxprep

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"unicode/utf16"
)

var crc32c = crc32.MakeTable(crc32.Castagnoli)

func readAt(source io.ReaderAt, offset uint64, count int) ([]byte, error) {
	data := make([]byte, count)
	_, err := source.ReadAt(data, int64(offset))
	return data, err
}

func validVHDXChecksum(data []byte) bool {
	expected := le.Uint32(data[4:])
	le.PutUint32(data[4:], 0)
	return crc32.Checksum(data, crc32c) == expected
}

func dataWriteGUID(source io.ReaderAt) (string, error) {
	identifier, err := readAt(source, 0, 8)
	if err != nil || string(identifier) != "vhdxfile" {
		return "", errors.New("missing VHDX signature")
	}
	var selected []byte
	for _, offset := range []uint64{64 << 10, 128 << 10} {
		header, err := readAt(source, offset, 4096)
		if err != nil || string(header[:4]) != "head" || !validVHDXChecksum(header) {
			continue
		}
		if selected != nil && le.Uint64(header[8:]) == le.Uint64(selected[8:]) && !bytes.Equal(selected, header) {
			return "", errors.New("ambiguous VHDX headers")
		}
		if selected == nil || le.Uint64(header[8:]) > le.Uint64(selected[8:]) {
			selected = header
		}
	}
	if selected == nil || le.Uint16(selected[66:]) != 1 || le.Uint16(selected[64:]) != 0 || guidFromDisk(selected[48:]) != "00000000-0000-0000-0000-000000000000" {
		return "", errors.New("VHDX has no supported clean header (possible pending log)")
	}
	id := guidFromDisk(selected[32:])
	if !validGUID(id) {
		return "", errors.New("invalid VHDX DataWriteGuid")
	}
	return id, nil
}

func childLocator(source io.ReaderAt, fileSize uint64) ([]byte, error) {
	const metadataGuid = "8b7ca206-4790-4b9a-b8fe-575f050f886e"
	const locatorGuid = "a8d35f2d-b30b-454d-abf7-d3d84834ab0c"
	var offset, length uint64
	for _, tableOffset := range []uint64{192 << 10, 256 << 10} {
		table, err := readAt(source, tableOffset, 64<<10)
		if err != nil || string(table[:4]) != "regi" || !validVHDXChecksum(table) {
			continue
		}
		entries := int(le.Uint32(table[8:]))
		if entries < 1 || entries > 2047 {
			return nil, errors.New("invalid VHDX region table")
		}
		found := false
		for index := 0; index < entries; index++ {
			entry := table[16+32*index:]
			if guidFromDisk(entry) != metadataGuid {
				continue
			}
			start, size := le.Uint64(entry[16:]), uint64(le.Uint32(entry[24:]))
			if found || start < 1<<20 || size < 64<<10 || start > fileSize || size > fileSize-start ||
				(offset != 0 && (offset != start || length != size)) {
				return nil, errors.New("invalid or ambiguous VHDX metadata region")
			}
			found, offset, length = true, start, size
		}
		if !found {
			return nil, errors.New("missing VHDX metadata region")
		}
	}
	if offset == 0 {
		return nil, errors.New("no valid VHDX region table")
	}
	table, err := readAt(source, offset, 64<<10)
	if err != nil || string(table[:8]) != "metadata" || le.Uint16(table[10:]) > 2047 {
		return nil, errors.New("invalid VHDX metadata table")
	}
	var locator []byte
	for index := 0; index < int(le.Uint16(table[10:])); index++ {
		entry := table[32+32*index:]
		if guidFromDisk(entry) != locatorGuid {
			continue
		}
		start, size := uint64(le.Uint32(entry[16:])), uint64(le.Uint32(entry[20:]))
		if locator != nil || start < 64<<10 || size < 20 || size > 8192 || start > length || size > length-start {
			return nil, errors.New("invalid or duplicate VHDX parent locator")
		}
		locator, err = readAt(source, offset+start, int(size))
		if err != nil {
			return nil, err
		}
	}
	if locator == nil {
		return nil, errors.New("active VHDX has no parent locator")
	}
	return locator, nil
}

func verifyParentLocator(data []byte, baseKey, parentID string) error {
	if !sumPattern.MatchString(baseKey) || !validGUID(parentID) {
		return errors.New("parent verification requires a valid BaseKey and DataWriteGuid")
	}
	if len(data) < 44 || guidFromDisk(data) != "b04aefb7-d19e-4a81-b789-25b8e9445913" || le.Uint16(data[16:]) != 0 || le.Uint16(data[18:]) != 2 {
		return errors.New("child must have exactly a parent_linkage and a portable relative_path (no alternate locators)")
	}
	values := make(map[string]string, 2)
	for index := 0; index < 2; index++ {
		entry := data[20+12*index:]
		decode := func(offsetField, lengthField int) (string, error) {
			start, count := int(le.Uint32(entry[offsetField:])), int(le.Uint16(entry[lengthField:]))
			if start < 44 || start > len(data) || count == 0 || count%2 != 0 || count > len(data)-start {
				return "", errors.New("invalid VHDX locator field bounds")
			}
			units := make([]uint16, count/2)
			for index := range units {
				units[index] = le.Uint16(data[start+2*index:])
			}
			return string(utf16.Decode(units)), nil
		}
		key, err := decode(0, 8)
		if err != nil {
			return err
		}
		value, err := decode(4, 10)
		if err != nil {
			return err
		}
		values[key] = value
	}
	relative := `.\` + baseFileName(baseKey)
	if values["relative_path"] != relative || parseObjectGUID(values["parent_linkage"]) != parentID {
		return fmt.Errorf("child parent path or DataWriteGuid does not match the selected base %s", relative)
	}
	return nil
}

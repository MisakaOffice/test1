package winpackage

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"errors"
)

func validateDriver(data []byte) error {
	if len(data) < 64 || string(data[:2]) != "MZ" {
		return errors.New("missing DOS header")
	}
	peOffset := uint64(binary.LittleEndian.Uint32(data[0x3c:]))
	if peOffset < 64 || peOffset+24 > uint64(len(data)) || string(data[peOffset:peOffset+4]) != "PE\x00\x00" {
		return errors.New("missing or truncated PE header")
	}
	coff := data[peOffset+4:]
	sectionCount := uint64(binary.LittleEndian.Uint16(coff[2:]))
	optionalSize := uint64(binary.LittleEndian.Uint16(coff[16:]))
	sectionsOffset := peOffset + 24 + optionalSize
	sectionsEnd := sectionsOffset + sectionCount*40
	if sectionCount == 0 || sectionCount > 96 || sectionsEnd > uint64(len(data)) {
		return errors.New("invalid PE section table")
	}
	if binary.LittleEndian.Uint64(coff[8:]) != 0 {
		return errors.New("unexpected COFF symbol table in driver image")
	}
	for offset := sectionsOffset; offset < sectionsEnd; offset += 40 {
		if binary.LittleEndian.Uint16(data[offset+32:]) != 0 {
			return errors.New("unexpected COFF section relocations in driver image")
		}
	}
	image, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		return err
	}
	header, amd64PE := image.OptionalHeader.(*pe.OptionalHeader64)
	if image.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || !amd64PE || header.Subsystem != pe.IMAGE_SUBSYSTEM_NATIVE ||
		image.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 {
		return errors.New("driver must be an executable AMD64 native PE32+ image")
	}
	if uint64(header.SizeOfHeaders) < sectionsEnd || uint64(header.SizeOfHeaders) > uint64(len(data)) ||
		header.SizeOfImage <= header.SizeOfHeaders || header.SectionAlignment == 0 || header.FileAlignment == 0 {
		return errors.New("invalid PE image or header size")
	}
	security := header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
	if security.VirtualAddress != 0 || security.Size != 0 {
		if security.VirtualAddress < header.SizeOfHeaders || security.Size < 8 ||
			security.VirtualAddress%8 != 0 ||
			uint64(security.VirtualAddress)+uint64(security.Size) > uint64(len(data)) {
			return errors.New("invalid or truncated PE certificate table")
		}
	}
	entryBacked := false
	for index, section := range image.Sections {
		if section.Size != 0 && (section.Offset < header.SizeOfHeaders ||
			uint64(section.Offset)+uint64(section.Size) > uint64(len(data))) {
			return errors.New("invalid or truncated PE section data")
		}
		virtualSize := max(section.VirtualSize, section.Size)
		if section.VirtualAddress < header.SizeOfHeaders ||
			uint64(section.VirtualAddress)+uint64(virtualSize) > uint64(header.SizeOfImage) {
			return errors.New("PE section outside the declared image")
		}
		if rangesOverlap(section.Offset, section.Size, security.VirtualAddress, security.Size) {
			return errors.New("PE section overlaps the certificate table")
		}
		for _, earlier := range image.Sections[:index] {
			if rangesOverlap(section.Offset, section.Size, earlier.Offset, earlier.Size) ||
				rangesOverlap(section.VirtualAddress, virtualSize, earlier.VirtualAddress, max(earlier.VirtualSize, earlier.Size)) {
				return errors.New("overlapping PE sections")
			}
		}
		if section.Characteristics&pe.IMAGE_SCN_MEM_EXECUTE != 0 && header.AddressOfEntryPoint >= section.VirtualAddress &&
			header.AddressOfEntryPoint-section.VirtualAddress < min(section.VirtualSize, section.Size) {
			entryBacked = true
		}
	}
	if !entryBacked || header.AddressOfEntryPoint < header.SizeOfHeaders {
		return errors.New("entry point is not in file-backed executable PE data")
	}
	return nil
}

func rangesOverlap(first, firstSize, second, secondSize uint32) bool {
	return firstSize != 0 && secondSize != 0 &&
		uint64(first) < uint64(second)+uint64(secondSize) && uint64(second) < uint64(first)+uint64(firstSize)
}

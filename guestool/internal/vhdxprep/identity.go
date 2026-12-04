package vhdxprep

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	espType   = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	msrType   = "e3c9e316-0b5c-4db8-817d-f92df00215ae"
	linuxType = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	basicType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
)

var le = binary.LittleEndian

func guidFromDisk(data []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", le.Uint32(data), le.Uint16(data[4:]), le.Uint16(data[6:]), data[8:10], data[10:16])
}

type extent struct {
	disk          uint32
	start, length uint64
}

type partition struct {
	id, kind      string
	number        uint32
	start, length uint64
	attributes    uint64
}

type diskLayout struct {
	id    string
	parts []partition
}

func parseGPT(buffer []byte) (diskLayout, error) {
	const headerBytes, entryBytes, gpt = 48, 144, 1
	if len(buffer) < headerBytes || le.Uint32(buffer) != gpt {
		return diskLayout{}, errors.New("disk does not have a GPT layout")
	}
	count := le.Uint32(buffer[4:])
	start, length := le.Uint64(buffer[24:]), le.Uint64(buffer[32:])
	const maxOffset = 1<<63 - 1
	layout := diskLayout{id: guidFromDisk(buffer[8:24])}
	if count == 0 || count > 128 || int(count) > (len(buffer)-headerBytes)/entryBytes ||
		start == 0 || start > maxOffset || length == 0 || length > maxOffset-start || !validGUID(layout.id) {
		return diskLayout{}, errors.New("invalid GPT layout header")
	}
	for index := 0; index < int(count); index++ {
		data := buffer[headerBytes+index*entryBytes:]
		if le.Uint32(data) != gpt {
			return diskLayout{}, errors.New("invalid non-GPT partition entry")
		}
		part := partition{number: le.Uint32(data[24:]), start: le.Uint64(data[8:]), length: le.Uint64(data[16:]),
			kind: guidFromDisk(data[32:]), id: guidFromDisk(data[48:]), attributes: le.Uint64(data[64:])}
		if part.number == 0 || !validGUID(part.id) || !validGUID(part.kind) || part.id == layout.id ||
			part.start < start || part.start >= start+length || part.length == 0 || part.length > start+length-part.start {
			return diskLayout{}, errors.New("invalid GPT partition identity or bounds")
		}
		for _, previous := range layout.parts {
			if previous.id == part.id || previous.number == part.number ||
				(part.start < previous.start+previous.length && previous.start < part.start+part.length) {
				return diskLayout{}, errors.New("duplicate or overlapping GPT partition")
			}
		}
		layout.parts = append(layout.parts, part)
	}
	return layout, nil
}

func validateTargetLayout(layout diskLayout, esp, cache extent, config Config) error {
	if esp.disk != cache.disk || layout.id != config.DiskGUID || len(layout.parts) != 4 {
		return errors.New("P1 and P4 must be on the same confirmed four-partition GPT disk")
	}
	end := uint64(0)
	for index, kind := range []string{espType, msrType, linuxType, basicType} {
		found := false
		for _, part := range layout.parts {
			if part.number != uint32(index+1) {
				continue
			}
			if part.kind != kind || part.start < end {
				return errors.New("target disk must contain ordered ESP/MSR/CloudOS/NTFS GPT entries")
			}
			if index == 0 && (part.id != config.ESPPartUUID || part.start != esp.start || part.length != esp.length) {
				return errors.New("ESP does not match the whole P1 extent and expected partition GUID")
			}
			if index == 3 && (part.id != config.CachePartUUID || part.start != cache.start || part.length != cache.length || part.attributes & ^uint64(1<<63) != 0) {
				return errors.New("cache does not match the whole writable basic-data P4 extent and expected partition GUID")
			}
			end, found = part.start+part.length, true
			break
		}
		if !found {
			return errors.New("target disk is missing a required GPT partition")
		}
	}
	return nil
}

func parseBootOption(option []byte) (partition, error) {
	invalid := errors.New("UEFI BootCurrent does not identify one unambiguous GPT boot partition")
	if len(option) < 8 || le.Uint32(option)&1 == 0 {
		return partition{}, invalid
	}
	length := int(le.Uint16(option[4:]))
	for offset := 6; offset+2 <= len(option); offset += 2 {
		if le.Uint16(option[offset:]) != 0 {
			continue
		}
		if length <= 4 || offset+2+length > len(option) {
			return partition{}, invalid
		}
		nodes := option[offset+2 : offset+2+length]
		var disk partition
		for len(nodes) >= 4 {
			size := int(le.Uint16(nodes[2:]))
			if size < 4 || size > len(nodes) {
				return partition{}, invalid
			}
			switch {
			case nodes[0] == 0x7f:
				if nodes[1] == 0xff && size == 4 && size == len(nodes) && validGUID(disk.id) && disk.number > 0 && disk.start > 0 && disk.length > 0 {
					return disk, nil
				}
				return partition{}, invalid
			case nodes[0] == 4 && nodes[1] == 1:
				if disk.id != "" || size != 42 || nodes[40] != 2 || nodes[41] != 2 {
					return partition{}, invalid
				}
				disk = partition{id: guidFromDisk(nodes[24:]), number: le.Uint32(nodes[4:]), start: le.Uint64(nodes[8:]), length: le.Uint64(nodes[16:])}
			}
			nodes = nodes[size:]
		}
		return partition{}, invalid
	}
	return partition{}, invalid
}

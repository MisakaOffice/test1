package layerboot

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"
)

func TestProbeDiskFixture(t *testing.T) {
	payload := []byte("fixture payload")
	data, err := makeProbeDisk(
		probePartition{espType, outerVolume, []diskFile{{`EFI\CloudOS\layerboot.cfg`, payload}}},
		probePartition{dataType, outerESP, []diskFile{{`TCI\DEMO\layer-active.qcow2`, payload}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data[510:512], []byte{0x55, 0xaa}) || data[450] != 0xee {
		t.Fatal("missing protective MBR")
	}
	for _, number := range []int{1, len(data)/sectorSize - 1} {
		header := append([]byte(nil), data[number*sectorSize:(number+1)*sectorSize]...)
		if string(header[:8]) != "EFI PART" || binary.LittleEndian.Uint64(header[24:]) != uint64(number) {
			t.Fatalf("GPT header at LBA %d is invalid", number)
		}
		wantCRC := binary.LittleEndian.Uint32(header[16:])
		clear(header[16:20])
		if crc32.ChecksumIEEE(header[:92]) != wantCRC {
			t.Fatal("invalid GPT header checksum")
		}
		entryOffset := binary.LittleEndian.Uint64(header[72:]) * sectorSize
		entries := data[entryOffset : entryOffset+16*1024]
		if crc32.ChecksumIEEE(entries) != binary.LittleEndian.Uint32(header[88:]) ||
			!bytes.Equal(entries[16:32], []byte{0x04, 0x03, 0x02, 0x01, 0x06, 0x05, 0x08, 0x07, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}) ||
			!bytes.Equal(entries[128:144], dataType[:]) || binary.LittleEndian.Uint64(entries[160:]) != partitionLBA+volumeSectors {
			t.Fatal("invalid GPT partition table or on-disk GUID byte order")
		}
	}
	volume := data[partitionLBA*sectorSize:]
	if string(volume[54:62]) != "FAT16   " || !bytes.Equal(volume[510:512], []byte{0x55, 0xaa}) {
		t.Fatal("missing FAT16 boot sector")
	}
	if !bytes.Contains(volume, []byte{'l', 0, 'a', 0, 'y', 0, 'e', 0, 'r', 0, 'b', 0, 'o', 0, 'o', 0, 't', 0, '.', 0, 'c', 0, 'f', 0, 'g', 0}[:10]) || bytes.Count(volume, payload) != 2 {
		t.Fatal("missing long file name or file contents")
	}
	for _, offset := range markerOffsets {
		if offset/sectorSize >= int(binary.LittleEndian.Uint16(volume[14:])) || !bytes.Equal(volume[offset:offset+sectorSize], make([]byte, sectorSize)) {
			t.Fatalf("probe marker offset %d is not in a blank reserved sector", offset)
		}
	}
}

func TestProbeSerialContract(t *testing.T) {
	const nonce = "0123456789abcdef0123456789abcdef"
	const success = "CLOUDOS_LAYERBOOT_OK:" + nonce
	const notFound = "0x800000000000000e"
	const compromised = "0x8000000000000021"
	const rejected = "CLOUDOS_LAYERBOOT_LOADER_REJECTED:"
	const noTop = "CLOUDOS_LAYERBOOT_PROBE_FAIL:top"
	for _, example := range []struct {
		label, serial, wantRejection string
		exit                         int
		wantMissingTop, passed       bool
	}{
		{"chain", "booting\r\n" + success + "\r\n", "", 33, false, true},
		{"duplicated marker", success + "\n" + success, "", 33, false, false},
		{"stale marker", success + "extra\n", "", 33, false, false},
		{"wrong exit", success + "\n", "", 35, false, false},
		{"wrong volume", rejected + notFound + "\r\n", notFound, 35, false, true},
		{"wrong status", rejected + compromised + "\r\n", notFound, 35, false, false},
		{"wrong image", noTop + "\n" + rejected + compromised, compromised, 35, true, true},
		{"wrong image unrelated failure", rejected + compromised + "\n", compromised, 35, true, false},
		{"wrong volume started probe", noTop + "\n" + rejected + notFound, notFound, 35, false, false},
		{"timeout is never success", rejected + notFound + "\n", notFound, -1, false, false},
		{"wrapper could not load EFI", "CLOUDOS_LAYERBOOT_LAUNCHER_FAIL\n", notFound, 35, false, false},
	} {
		t.Run(example.label, func(t *testing.T) {
			err := checkProbeSerial(example.serial, example.exit, nonce, example.wantRejection, example.wantMissingTop)
			if (err == nil) != example.passed {
				t.Fatalf("unexpected serial verdict: %v", err)
			}
		})
	}
}

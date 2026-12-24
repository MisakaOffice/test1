package disklayout

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFixtureImageContainsMatchingGPTCopies(t *testing.T) {
	for _, test := range []struct {
		name   string
		sector uint64
	}{{"512n", 512}, {"4kn", 4096}} {
		t.Run(test.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "blank.img")
			identity, err := WriteFixtureImage(t.Context(), output, test.sector)
			if err != nil {
				t.Fatal(err)
			}
			if !validRegistration(fixtureMounts, identity) {
				t.Fatalf("invalid generated identity: %+v", identity)
			}
			file, err := os.Open(output)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			stat, err := file.Stat()
			if err != nil || !stat.Mode().IsRegular() || stat.Size() != 128_000_000_000 {
				t.Fatalf("bad image file: %v, %v", stat, err)
			}
			mbr := readGPTAt(t, file, 0, 512)
			if mbr[450] != 0xee || leUint32(mbr[454:]) != 1 || leUint32(mbr[458:]) != uint32(128_000_000_000/test.sector-1) || !bytes.Equal(mbr[510:], []byte{0x55, 0xaa}) {
				t.Fatal("invalid protective MBR")
			}
			lastLBA := uint64(stat.Size())/test.sector - 1
			primary := readGPTAt(t, file, test.sector, test.sector)
			backup := readGPTAt(t, file, lastLBA*test.sector, test.sector)
			entries := checkFixtureGPT(t, file, primary, test.sector, 1, lastLBA, 2, identity)
			backupEntries := checkFixtureGPT(t, file, backup, test.sector, lastLBA, 1, lastLBA-16384/test.sector, identity)
			if !bytes.Equal(entries, backupEntries) {
				t.Fatal("primary and backup entry arrays differ")
			}
			plan, err := Preview(128_000_000_000, 12)
			if err != nil {
				t.Fatal(err)
			}
			guids := [4]string{identity.ESPPARTUUID, "", identity.CloudPARTUUID, identity.CachePARTUUID}
			for index, part := range plan.Partitions {
				entry := entries[128*index:]
				if fixtureGUID(entry[:16]) != part.TypeGUID || (guids[index] != "" && fixtureGUID(entry[16:32]) != guids[index]) ||
					leUint64(entry[32:]) != part.OffsetBytes/test.sector || leUint64(entry[40:])+1 != (part.OffsetBytes+part.SizeBytes)/test.sector {
					t.Fatalf("unexpected GPT entry %d", index+1)
				}
				if sample := readGPTAt(t, file, part.OffsetBytes, test.sector); !bytes.Equal(sample, make([]byte, test.sector)) {
					t.Fatalf("metadata-only fixture changed the payload of partition %d", index+1)
				}
			}
			msr := fixtureGUID(entries[128+16 : 128+32])
			if !validGUID(msr) || msr == identity.DiskGUID || msr == identity.ESPPARTUUID || msr == identity.CloudPARTUUID || msr == identity.CachePARTUUID {
				t.Fatal("MSR does not have a distinct nonzero GUID")
			}
			if !bytes.Equal(entries[4*128:], make([]byte, len(entries)-4*128)) {
				t.Fatal("unexpected data partition")
			}
		})
	}
}

func TestWriteFixtureImageNeverReplacesAnExistingPath(t *testing.T) {
	output := filepath.Join(t.TempDir(), "existing.img")
	if err := os.WriteFile(output, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFixtureImage(t.Context(), output, 512); err == nil {
		t.Fatal("accepted existing output")
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "original" {
		t.Fatalf("existing file changed: %q, %v", data, err)
	}
	if _, err := WriteFixtureImage(t.Context(), filepath.Dir(output), 512); err == nil {
		t.Fatal("accepted directory output")
	}
}

func readGPTAt(t *testing.T, file io.ReaderAt, offset, size uint64) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := file.ReadAt(data, int64(offset)); err != nil {
		t.Fatal(err)
	}
	return data
}

func checkFixtureGPT(t *testing.T, file io.ReaderAt, header []byte, sector, current, other, table uint64, identity Identity) []byte {
	t.Helper()
	if string(header[:8]) != "EFI PART" || leUint32(header[8:]) != 65536 || leUint32(header[12:]) != 92 ||
		leUint64(header[24:]) != current || leUint64(header[32:]) != other ||
		leUint64(header[40:]) != 2+16384/sector || leUint64(header[48:]) != 128_000_000_000/sector-2-16384/sector ||
		fixtureGUID(header[56:72]) != identity.DiskGUID || leUint64(header[72:]) != table || leUint32(header[80:]) != 128 || leUint32(header[84:]) != 128 {
		t.Fatal("invalid GPT header")
	}
	checksum := leUint32(header[16:])
	clear(header[16:20])
	if checksum != crc32.ChecksumIEEE(header[:92]) {
		t.Fatal("invalid GPT header CRC")
	}
	entries := readGPTAt(t, file, table*sector, 16384)
	if leUint32(header[88:]) != crc32.ChecksumIEEE(entries) {
		t.Fatal("invalid GPT entry CRC")
	}
	return entries
}

func fixtureGUID(input []byte) string {
	const hex = "0123456789abcdef"
	var output strings.Builder
	for _, index := range []int{3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15} {
		if index == 5 || index == 7 || index == 8 || index == 10 {
			output.WriteByte('-')
		}
		output.WriteByte(hex[input[index]>>4])
		output.WriteByte(hex[input[index]&15])
	}
	return output.String()
}

func leUint32(data []byte) uint32 { return binary.LittleEndian.Uint32(data) }
func leUint64(data []byte) uint64 { return binary.LittleEndian.Uint64(data) }

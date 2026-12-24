package factorynative

import (
	"bytes"
	"hash/crc32"
	"math"
	"os"
	"strings"
	"testing"
)

func TestGPTProtectiveMBRSizeCompatibility(t *testing.T) {
	const sector, sizeOffset = 512, 458
	const badPMBR = "invalid or hybrid GPT protective MBR"
	registered := fixtureProfile(t)
	image := gptFixture(t, registered)
	lastLBA := uint32(len(image)/sector - 1)
	backupHeader := len(image) - sector
	backupTable := backupHeader - 128*128
	copy(image[446:462], []byte{0, 0, 2, 0, 0xee, 0xfe, 0x7f, 0x44, 1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	for _, test := range []struct {
		name    string
		change  func([]byte)
		wantErr string
	}{
		{name: "observed saturated entry"},
		{name: "exact coverage", change: func(data []byte) { le.PutUint32(data[sizeOffset:], lastLBA) }},
		{name: "short coverage", change: func(data []byte) { le.PutUint32(data[sizeOffset:], lastLBA-1) }, wantErr: badPMBR},
		{name: "long coverage", change: func(data []byte) { le.PutUint32(data[sizeOffset:], lastLBA+1) }, wantErr: badPMBR},
		{name: "near saturation", change: func(data []byte) { le.PutUint32(data[sizeOffset:], math.MaxUint32-1) }, wantErr: badPMBR},
		{name: "wrong start", change: func(data []byte) { le.PutUint32(data[454:], 2) }, wantErr: badPMBR},
		{name: "hybrid MBR", change: func(data []byte) {
			copy(data[462:478], []byte{0, 0, 2, 0, 0x07, 0xfe, 0xff, 0xff, 0, 0x10, 0, 0, 0, 4, 0, 0})
		}, wantErr: badPMBR},
		{name: "bad backup header CRC", change: func(data []byte) { data[backupHeader+16] ^= 1 }, wantErr: "invalid GPT header/table"},
		{name: "bad backup table CRC", change: func(data []byte) { data[backupTable+56] ^= 1 }, wantErr: "invalid GPT header/table"},
		{name: "valid but different backup", change: func(data []byte) {
			data[backupTable+56] ^= 1
			header := data[backupHeader:]
			le.PutUint32(header[88:], crc32.ChecksumIEEE(data[backupTable:backupHeader]))
			clear(header[16:20])
			le.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		}, wantErr: "primary and backup GPT disagree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := bytes.Clone(image)
			if test.change != nil {
				test.change(data)
			}
			disk, err := readGPT(bytes.NewReader(data), uint64(len(data)), sector)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("readGPT: %v, want error containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := validateOuter(registered, disk); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOperatorSuppliedGPT(t *testing.T) {
	path := os.Getenv("FACTORY_TEST_GPT")
	if path == "" {
		t.Skip("set FACTORY_TEST_GPT to an offline raw GPT image with 512-byte sectors")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("not an offline regular image: %v", err)
	}
	image, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	disk, err := readGPT(image, uint64(info.Size()), 512)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("readGPT verified %d partitions and both GPT copies for disk %s", len(disk.parts), disk.id)
}

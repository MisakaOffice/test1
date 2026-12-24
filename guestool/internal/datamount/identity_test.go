package datamount

import (
	"encoding/binary"
	"strings"
	"testing"

	"clouddesktop/shared/vhdx"
)

func TestPersonalDiskOwnerPathComponent(t *testing.T) {
	if !safeComponent("user_01-lab") {
		t.Fatal("valid owner directory rejected")
	}
	for _, value := range []string{`..`, `..\new`, `file:stream`, `NUL`, `lpt9`, `con`, `user.`, `\\.\PhysicalDrive9`, `E:raw`, ``} {
		if safeComponent(value) {
			t.Errorf("accepted unsafe owner directory %q", value)
		}
	}
}

func TestParseProtectedConfiguration(t *testing.T) {
	key := strings.Repeat("ab", 32)
	valid := `{"cache_partuuid":"` + testCache + `","key_hex":"` + key + `"}`
	config, err := parseConfig([]byte(valid))
	if err != nil || config.cachePARTUUID != testCache || len(config.key) != 32 || config.key[31] != 0xab {
		t.Fatal("valid configuration not parsed")
	}
	for _, data := range []string{
		valid + `{}`, strings.Replace(valid, `"key_hex":`, `"other":`, 1),
		strings.TrimSuffix(valid, "}") + `,"key_hex":"` + key + `"}`,
		strings.Replace(valid, key, "bad-secret", 1), strings.Replace(valid, key, strings.Repeat("00", 32), 1),
	} {
		if _, err := parseConfig([]byte(data)); err == nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "bad-secret") {
			t.Fatal("invalid configuration accepted or logged")
		}
	}
}

func TestSafeAttachedPathIsCanonical(t *testing.T) {
	if number, err := physicalDriveNumber(testDevice); err != nil || number != 9 {
		t.Fatalf("canonical path rejected: %d, %v", number, err)
	}
	for _, path := range []string{`\\.\PhysicalDrive09`, `\\.\PhysicalDrive9\foo`, `\\.\C:`, `\\?\GLOBALROOT\Device\Harddisk0`, `\\.\PhysicalDrive4294967296`} {
		if _, err := physicalDriveNumber(path); err == nil {
			t.Fatalf("accepted unsafe device %q", path)
		}
	}
}

func TestLegacyVolumeMappingMustBeAttestedByExactExtent(t *testing.T) {
	want := diskExtent{disk: 16, start: 1 << 20, length: 15 << 20}
	if err := verifyVolumeExtent(want, want); err != nil {
		t.Fatal(err)
	}
	for _, current := range []diskExtent{{}, {disk: 17, start: want.start, length: want.length},
		{disk: want.disk, start: want.start + 512, length: want.length}, {disk: want.disk, start: want.start, length: want.length + 512}} {
		if err := verifyVolumeExtent(want, current); err == nil {
			t.Fatal("different or unknown extent accepted")
		}
	}
}

func TestGPTLayoutAcceptsOnlyExactSingleBasicDataPartition(t *testing.T) {
	data := testLayout(t, testCache, testPartition)
	layout, err := parseGPTLayout(data)
	want := diskExtent{disk: 9, start: 1 << 20, length: 15 << 20}
	if err != nil || !strings.EqualFold(layout.id.String(), testCache) || layout.onlyDataPartition(testPartition, 9) != want {
		t.Fatalf("valid GPT layout rejected: %+v, %v", layout, err)
	}
	for name, mutate := range map[string]func([]byte){
		"wrong GUID": func(buf []byte) { buf[96]++ },
		"wrong type": func(buf []byte) { buf[80]++ },
		"service":    func(buf []byte) { buf[77] = 1 },
		"read only":  func(buf []byte) { buf[119] |= 0x10 },
		"out of bounds": func(buf []byte) {
			binary.LittleEndian.PutUint64(buf[64:], 1<<60)
		},
		"ambiguous": func(buf []byte) { binary.LittleEndian.PutUint32(buf[4:], 2) },
	} {
		t.Run(name, func(t *testing.T) {
			buf := append(append([]byte(nil), data...), data[48:]...)
			mutate(buf)
			result, err := parseGPTLayout(buf)
			if err == nil && result.onlyDataPartition(testPartition, 9) != (diskExtent{}) {
				t.Fatal("accepted invalid layout")
			}
		})
	}
}

func testLayout(t *testing.T, disk, part string) []byte {
	t.Helper()
	buf := make([]byte, 48+144)
	binary.LittleEndian.PutUint32(buf, 1)
	binary.LittleEndian.PutUint32(buf[4:], 1)
	putTestGUID(t, buf[8:], disk)
	binary.LittleEndian.PutUint64(buf[24:], 1<<20)
	binary.LittleEndian.PutUint64(buf[32:], 16<<20)
	binary.LittleEndian.PutUint32(buf[40:], 128)
	binary.LittleEndian.PutUint32(buf[48:], 1)
	binary.LittleEndian.PutUint64(buf[56:], 1<<20)
	binary.LittleEndian.PutUint64(buf[64:], 15<<20)
	binary.LittleEndian.PutUint32(buf[72:], 1)
	putTestGUID(t, buf[80:], "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7")
	putTestGUID(t, buf[96:], part)
	return buf
}

func TestP4RequiresExactCachePartitionInInstalledLayout(t *testing.T) {
	data := testLayout(t, testCache, testPartition)
	entry := append([]byte(nil), data[48:]...)
	data = append(data[:48], entry...)
	for index := 1; index < 4; index++ {
		data = append(data, entry...)
	}
	binary.LittleEndian.PutUint32(data[4:], 4)
	kinds := []string{"c12a7328-f81f-11d2-ba4b-00a0c93ec93b", "e3c9e316-0b5c-4db8-817d-f92df00215ae", "0fc63daf-8483-4772-8e79-3d69d8477de4", "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"}
	for index, kind := range kinds {
		item := data[48+144*index:]
		binary.LittleEndian.PutUint64(item[8:], uint64(index+1)<<20)
		binary.LittleEndian.PutUint64(item[16:], 1<<20)
		binary.LittleEndian.PutUint32(item[24:], uint32(index+1))
		putTestGUID(t, item[32:], kind)
		item[48] += byte(3 - index)
	}
	layout, err := parseGPTLayout(data)
	if err != nil {
		t.Fatal(err)
	}
	if p4 := layout.cachePartition(testPartition, 2); p4 != (diskExtent{disk: 2, start: 4 << 20, length: 1 << 20}) {
		t.Fatalf("invalid cache result: %+v", p4)
	}
	for _, modify := range []func(*gptLayout){
		func(layout *gptLayout) { layout.partitions[2].kind = basicDataType },
		func(layout *gptLayout) { layout.partitions[3].number = 8 },
		func(layout *gptLayout) { layout.partitions[3].attrs = 1 << 60 },
		func(layout *gptLayout) { layout.partitions = layout.partitions[1:] },
	} {
		copy, err := parseGPTLayout(data)
		if err != nil {
			t.Fatal(err)
		}
		modify(&copy)
		if copy.cachePartition(testPartition, 2) != (diskExtent{}) {
			t.Fatal("accepted an invalid P4 layout")
		}
	}
}

func putTestGUID(t *testing.T, buf []byte, value string) {
	t.Helper()
	id, err := vhdx.ParseGUID(value)
	if err != nil {
		t.Fatal(err)
	}
	copy(buf, id[:])
}

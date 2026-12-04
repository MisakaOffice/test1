package vhdxprep

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"strings"
	"testing"
)

func putGUID(dst []byte, id string) {
	data, _ := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	binary.LittleEndian.PutUint32(dst, binary.BigEndian.Uint32(data))
	binary.LittleEndian.PutUint16(dst[4:], binary.BigEndian.Uint16(data[4:]))
	binary.LittleEndian.PutUint16(dst[6:], binary.BigEndian.Uint16(data[6:]))
	copy(dst[8:], data[8:])
}

func fakeDiskLayout() []byte {
	data := make([]byte, 48+4*144)
	binary.LittleEndian.PutUint32(data, 1)
	binary.LittleEndian.PutUint32(data[4:], 4)
	putGUID(data[8:], testDisk)
	binary.LittleEndian.PutUint64(data[24:], 1<<20)
	binary.LittleEndian.PutUint64(data[32:], 4<<30)
	for index, entry := range []struct{ id, kind string }{
		{testESP, espType}, {"d896a63a-114a-404b-af0d-ddef14598d03", msrType},
		{"cffabea3-adfb-4948-9d36-82990c3d2d6b", linuxType}, {testCache, basicType},
	} {
		part := data[48+144*index:]
		binary.LittleEndian.PutUint32(part, 1)
		binary.LittleEndian.PutUint64(part[8:], 1<<20+uint64(index)*(256<<20))
		binary.LittleEndian.PutUint64(part[16:], 256<<20)
		binary.LittleEndian.PutUint32(part[24:], uint32(index+1))
		putGUID(part[32:], entry.kind)
		putGUID(part[48:], entry.id)
	}
	return data
}

func TestTargetGPTMatchesWholeVolumeAndLayout(t *testing.T) {
	esp := extent{disk: 7, start: 1 << 20, length: 256 << 20}
	cache := extent{disk: 7, start: 1<<20 + 3*(256<<20), length: 256 << 20}
	for name, mutate := range map[string]func([]byte){
		"wrong layout":   func(data []byte) { putGUID(data[48+2*144+32:], basicType) },
		"wrong GUID":     func(data []byte) { putGUID(data[48+3*144+48:], testWindows) },
		"duplicate GUID": func(data []byte) { putGUID(data[48+2*144+48:], testCache) },
		"wrong extent":   func(data []byte) { binary.LittleEndian.PutUint64(data[48+3*144+16:], cache.length-512) },
		"overlap":        func(data []byte) { binary.LittleEndian.PutUint64(data[48+2*144+8:], esp.start) },
		"shadow copy":    func(data []byte) { binary.LittleEndian.PutUint64(data[48+3*144+64:], 1<<61) },
		"extra part":     func(data []byte) { binary.LittleEndian.PutUint32(data[4:], 5) },
	} {
		t.Run(name, func(t *testing.T) {
			data := fakeDiskLayout()
			mutate(data)
			layout, err := parseGPT(data)
			if err == nil && validateTargetLayout(layout, esp, cache, exampleConfig()) == nil {
				t.Fatal("accepted incorrect GPT")
			}
		})
	}
	layout, err := parseGPT(fakeDiskLayout())
	if err != nil || validateTargetLayout(layout, esp, cache, exampleConfig()) != nil {
		t.Fatalf("failed to verify valid layout: %+v, %v", layout, err)
	}
	cache.disk++
	if validateTargetLayout(layout, esp, cache, exampleConfig()) == nil {
		t.Fatal("accepted cache on another disk")
	}
}

func TestBootCurrentMustProvideAUniqueGPTDevice(t *testing.T) {
	data := make([]byte, 8+42+4)
	data[0], data[4] = 1, 46
	node := data[8:]
	node[0], node[1], node[2] = 4, 1, 42
	binary.LittleEndian.PutUint32(node[4:], 1)
	binary.LittleEndian.PutUint64(node[8:], 2048)
	binary.LittleEndian.PutUint64(node[16:], 524288)
	putGUID(node[24:], testESP)
	node[40], node[41] = 2, 2
	copy(node[42:], []byte{0x7f, 0xff, 4, 0})
	got, err := parseBootOption(data)
	if err != nil || got.id != testESP || got.number != 1 || got.start != 2048 || got.length != 524288 {
		t.Fatalf("bad boot option decode: %+v %v", got, err)
	}
	for _, bad := range [][]byte{data[:20], append([]byte(nil), data...)} {
		bad[len(bad)-3] = 1
		if _, err := parseBootOption(bad); err == nil {
			t.Fatal("accepted incomplete or multi-instance UEFI path")
		}
	}
}

const testSiblingLocator = `.\base-` + testBaseKey + `.vhdx`

func fakeLocator(relative, extra string) []byte {
	entries := [][2]string{{"parent_linkage", "{" + testDisk + "}"}, {"relative_path", relative}}
	if extra != "" {
		entries = append(entries, [2]string{extra, `X:\Windows\x.vhdx`})
	}
	data := make([]byte, 20+12*len(entries))
	putGUID(data, "b04aefb7-d19e-4a81-b789-25b8e9445913")
	binary.LittleEndian.PutUint16(data[18:], uint16(len(entries)))
	for index, entry := range entries {
		for column, value := range entry {
			at := 20 + 12*index
			binary.LittleEndian.PutUint32(data[at+4*column:], uint32(len(data)))
			binary.LittleEndian.PutUint16(data[at+8+2*column:], uint16(2*len(value)))
			for _, character := range value {
				data = append(data, byte(character), 0)
			}
		}
	}
	return data
}

func TestParentLocatorRequiresExactSibling(t *testing.T) {
	valid := fakeLocator(testSiblingLocator, "")
	if err := verifyParentLocator(valid, testBaseKey, testDisk); err != nil {
		t.Fatal(err)
	}
	for name, relative := range map[string]string{
		"old cross-directory layout": `..\Bases\` + testBaseKey + `\base.vhdx`,
		"nested traversal":           `.\subdir\..\base-` + testBaseKey + `.vhdx`,
		"different base key":         `.\base-` + strings.Repeat("1", 64) + `.vhdx`,
		"missing dot prefix":         `base-` + testBaseKey + `.vhdx`,
		"different spelling":         `.\base-` + strings.ToUpper(testBaseKey) + `.vhdx`,
		"absolute path":              `P:\CloudOS\Boot\base-` + testBaseKey + `.vhdx`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := verifyParentLocator(fakeLocator(relative, ""), testBaseKey, testDisk); err == nil {
				t.Fatalf("accepted unexpected locator %q", relative)
			}
		})
	}
	for _, locator := range [][]byte{fakeLocator(testSiblingLocator, "absolute_win32_path"), fakeLocator(testSiblingLocator, "volume_path"), fakeLocator(testSiblingLocator, "relative_path"), bytes.Clone(valid[:60])} {
		if err := verifyParentLocator(locator, testBaseKey, testDisk); err == nil {
			t.Fatal("accepted a fallback, duplicate or truncated locator")
		}
	}
	if err := verifyParentLocator(valid, testBaseKey, testESP); err == nil {
		t.Fatal("accepted stale parent_data_write_guid")
	}
	legacy := `..\Bases\` + testBaseKey + `\base.vhdx`
	if err := verifyParentLocator(fakeLocator(legacy, ""), legacy, testDisk); err == nil {
		t.Fatal("accepted a cross-directory path instead of an expected base key")
	}
}

func fakeVHDX(locator []byte, dirty bool) []byte {
	data := make([]byte, (1<<20)+(64<<10)+len(locator))
	copy(data, "vhdxfile")
	for index, offset := range []int{64 << 10, 128 << 10} {
		header := data[offset : offset+4096]
		copy(header, "head")
		le.PutUint64(header[8:], uint64(index+1))
		putGUID(header[32:], testDisk)
		if dirty && index == 1 {
			putGUID(header[48:], testLoader)
		}
		le.PutUint16(header[66:], 1)
		le.PutUint32(header[4:], crc32.Checksum(header, crc32c))
	}
	for _, offset := range []int{192 << 10, 256 << 10} {
		regions := data[offset : offset+(64<<10)]
		copy(regions, "regi")
		le.PutUint32(regions[8:], 1)
		putGUID(regions[16:], "8b7ca206-4790-4b9a-b8fe-575f050f886e")
		le.PutUint64(regions[32:], 1<<20)
		le.PutUint32(regions[40:], uint32((64<<10)+len(locator)))
		le.PutUint32(regions[4:], crc32.Checksum(regions, crc32c))
	}
	metadata := data[1<<20:]
	copy(metadata, "metadata")
	le.PutUint16(metadata[10:], 1)
	putGUID(metadata[32:], "a8d35f2d-b30b-454d-abf7-d3d84834ab0c")
	le.PutUint32(metadata[48:], 64<<10)
	le.PutUint32(metadata[52:], uint32(len(locator)))
	copy(metadata[64<<10:], locator)
	return data
}

func TestVHDXChecksummedHeadersAndEmbeddedLocator(t *testing.T) {
	fixture := fakeVHDX(fakeLocator(testSiblingLocator, ""), false)
	base := bytes.NewReader(fixture)
	guid, err := dataWriteGUID(base)
	if err != nil || guid != testDisk {
		t.Fatalf("unexpected DataWriteGuid: %s, %v", guid, err)
	}
	locator, err := childLocator(base, uint64(len(fixture)))
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyParentLocator(locator, testBaseKey, guid); err != nil {
		t.Fatal(err)
	}
	if _, err := dataWriteGUID(bytes.NewReader(fakeVHDX(fakeLocator(testSiblingLocator, ""), true))); err == nil {
		t.Fatal("accepted pending log in the active VHDX header")
	}
	fixture[192<<10] = 'X'
	fixture[256<<10] = 'X'
	if _, err := childLocator(base, uint64(len(fixture))); err == nil {
		t.Fatal("accepted VHDX without a checksummed locator region")
	}
}

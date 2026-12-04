package factorynative

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clouddesktop/guestool/internal/vhdx"
)

func testSeal(t *testing.T) (profile, diskTarget, sealRecord) {
	t.Helper()
	registered := fixtureProfile(t)
	table, err := readGPT(bytes.NewReader(gptFixture(t, registered)), 4*mib, 512)
	if err != nil {
		t.Fatal(err)
	}
	disk := diskTarget{sector: 512, table: table, installed: true}
	record := newSeal(registered, disk)
	record.CacheSerial = 123
	record.Inner = registered.base
	for index, digest := range [2][32]byte{registered.base, registered.blank} {
		record.Images[index] = sealedImage{
			File:   sealedFile{Reference: uint64(100 + index), Sequence: 3, Size: 4 * mib, Modified: 101, Changed: 102, Protection: digest},
			SHA256: digest, Metadata: digest, VirtualDisk: registered.disk.String(), FileWrite: registered.esp.String(), DataWrite: registered.cache.String(),
		}
	}
	return registered, disk, record
}

func TestSealRejectsCorruptStaleOrUnregisteredRecords(t *testing.T) {
	registered, disk, record := testSeal(t)
	data, generation, err := encodeSeal(record)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, got, err := decodeSeal(data); err != nil || decoded != record || got != generation || !validSealGeneration(got) {
		t.Fatalf("round trip generation=%q, err=%v", got, err)
	}
	legacy, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range [][]byte{nil, legacy, data[:len(data)-2], append(bytes.Clone(data), '{'),
		bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
		bytes.Replace(data, []byte(generation), []byte(strings.Repeat("f", 64)), 1), bytes.Repeat([]byte{' '}, maxSealBytes+1)} {
		if _, _, err := decodeSeal(corrupt); err == nil {
			t.Fatalf("accepted invalid seal: %.120q", corrupt)
		}
	}
	if err := record.checkDeployment(registered, disk); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*profile, *diskTarget){
		"unknown hash": func(current *profile, _ *diskTarget) { current.base[0] ^= 1 },
		"wrong DMI":    func(current *profile, _ *diskTarget) { current.machine[0] ^= 1 },
		"wrong P3":     func(_ *profile, current *diskTarget) { current.table.parts[2].id[0] ^= 1 },
	} {
		t.Run(name, func(t *testing.T) {
			current, target := registered, disk
			target.table.parts = append([]partition(nil), disk.table.parts...)
			mutate(&current, &target)
			if err := record.checkDeployment(current, target); err == nil {
				t.Fatal("accepted mismatched enrollment")
			}
		})
	}
	changed := record.Images[0]
	changed.File.Sequence++
	if err := record.Images[0].matchFile(changed.File); err == nil {
		t.Fatal("accepted reused MFT record")
	}
	changed = record.Images[0]
	changed.Metadata[0] ^= 1
	if err := record.Images[0].matchImage(changed); err == nil {
		t.Fatal("accepted changed VHDX metadata")
	}
}

func TestSealAuthenticatesKnownFullHashes(t *testing.T) {
	registered := fixtureProfile(t)
	base := []byte("base payload")
	blank := []byte("blank payload")
	registered.base, registered.blank = sumBytes(base), sumBytes(blank)
	files := [3]chainSource{{Reader: bytes.NewReader(base), Size: int64(len(base))}, {}, {Reader: bytes.NewReader(blank), Size: int64(len(blank))}}
	if err := authenticateBaseline(context.Background(), registered, files); err != nil {
		t.Fatal(err)
	}
	for _, payload := range [][]byte{base, blank} {
		payload[len(payload)-1] ^= 1
		if err := authenticateBaseline(context.Background(), registered, files); err == nil {
			t.Fatal("accepted unknown content as a new baseline")
		}
		payload[len(payload)-1] ^= 1
	}
}

func TestQuickLogBudgetRefusesUnprovenEmptyJournal(t *testing.T) {
	if err := checkJournalReadBudget(journalFixture(1, 1, true), fixtureJournalSize, quickLogBytes); err != nil {
		t.Fatalf("valid restart should need only the prefix: %v", err)
	}
	prefix := bytes.Repeat([]byte{0xff}, logPrefixBytes)
	if err := checkJournalReadBudget(prefix, quickLogBytes, quickLogBytes); err != nil {
		t.Fatalf("bounded all-FF log should be eligible for a full tail check: %v", err)
	}
	if err := checkJournalReadBudget(prefix, quickLogBytes+1, quickLogBytes); err == nil || !strings.Contains(err.Error(), "maintenance") {
		t.Fatalf("unproven journal should require maintenance: %v", err)
	}
}

func TestQuickReadBudgetStaysFailedAfterAnIgnoredRead(t *testing.T) {
	source := &meteredReader{ReaderAt: strings.NewReader("abcdefgh")}
	reader := &boundedReaderAt{ctx: context.Background(), reader: source, remaining: 4}
	if _, err := reader.ReadAt(make([]byte, 5), 0); err == nil {
		t.Fatal("accepted over-budget read")
	}
	if !reader.exhausted.Load() || source.bytes != 0 {
		t.Fatal("over-budget read was not recorded or reached the underlying file")
	}
}

func TestWindowsProtectionRequiresTrustedOwnerAndNonWritableDACL(t *testing.T) {
	for _, fixture := range []struct {
		name   string
		change func([]byte)
		want   bool
	}{
		{"ordinary read, SYSTEM writes", nil, true},
		{"write data", func(data []byte) { data[64] |= 2 }, false},
		{"delete child via directory", func(data []byte) { data[64] |= 0x40 }, false},
		{"change ACL", func(data []byte) { data[66] |= 4 }, false},
		{"generic all", func(data []byte) { data[67] |= 0x10 }, false},
		{"ordinary owner", func(data []byte) { le.PutUint32(data[28:], 545) }, false},
		{"null DACL", func(data []byte) { le.PutUint32(data[16:], 0) }, false},
		{"unprotected DACL", func(data []byte) { data[3] &^= 0x10 }, false},
		{"unsupported ACE", func(data []byte) { data[60] = 5 }, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			data := []byte{
				1, 0, 4, 0x90, 20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 32, 0, 0, 0,
				1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0,
				2, 0, 48, 0, 2, 0, 0, 0,
				0, 0, 20, 0, 0, 0, 0, 0x10, 1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0,
				0, 0, 20, 0, 1, 0, 0, 0x80, 1, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0,
			}
			if fixture.change != nil {
				fixture.change(data)
			}
			if err := checkWindowsReadOnly(data); (err == nil) != fixture.want {
				t.Fatalf("read-only protection: %v", err)
			}
		})
	}
}

func TestNTFSReferenceRequiresExactRecordAndSequence(t *testing.T) {
	const evidence = "Dumping Inode 101 (0x65)\nMFT Record Seq. Numb.:\t 8 (0x8)\n"
	if ref, err := parseNTFSReference([]byte(evidence)); err != nil || ref != (ntfsReference{101, 8}) {
		t.Fatalf("reference=%+v, err=%v", ref, err)
	}
	for _, invalid := range []string{evidence + evidence, strings.Replace(evidence, "(0x65)", "(0x66)", 1),
		strings.Replace(evidence, "8 (0x8)", "0 (0x0)", 1), strings.Split(evidence, "\n")[0],
		"Dumping Inode 2 (0x2)\nMFT Record Seq. Numb.:\t 2 (0x2)\n"} {
		if _, err := parseNTFSReference([]byte(invalid)); err == nil {
			t.Fatalf("accepted invalid MFT evidence %q", invalid)
		}
	}
}

func TestSealedChainReadsOnlyBoundedMetadataAndEffectiveActive(t *testing.T) {
	registered, _, record := testSeal(t)
	const virtualSize = 12 * mib
	dir := t.TempDir()
	load := func(name string, parent *vhdx.ParentSpec) ([]byte, *vhdx.Info) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := vhdx.Create(path, vhdx.CreateOptions{VirtualDiskSize: virtualSize, BlockSize: 2 * mib, VirtualDiskID: registered.disk, Parent: parent}); err != nil {
			t.Fatal(err)
		}
		info, err := vhdx.Inspect(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data, info
	}
	base, parent := load(baseName, nil)
	base = append(base, make([]byte, virtualSize)...)
	for block := range virtualSize / (2 * mib) {
		le.PutUint64(base[parent.BATOffset+uint64(block*8):], uint64((4+2*block)*mib)|vhdx.PayloadBlockFullyPresent)
	}
	params := base[parent.MetadataOffset:]
	for index := range le.Uint16(params[10:]) {
		entry := params[32+index*32:]
		if bytes.Equal(entry[:16], fileParamsID[:]) {
			params[le.Uint32(entry[16:])+4] = 1
		}
	}
	locator := &vhdx.ParentSpec{DataWriteGUID: parent.DataWriteGUID, RelativePath: baseName}
	active, activeInfo := load(activeName, locator)
	blank, _ := load(blankName, locator)
	sources := func() ([3]chainSource, [3]*meteredReader) {
		var data [3]chainSource
		var meters [3]*meteredReader
		for index, content := range [][]byte{base, active, blank} {
			meters[index] = &meteredReader{ReaderAt: bytes.NewReader(content)}
			data[index] = chainSource{Reader: meters[index], Size: int64(len(content))}
		}
		return data, meters
	}
	deep, deepMeters := sources()
	registered.base, registered.blank = sumBytes(base), sumBytes(blank)
	started := time.Now()
	if err := authenticateBaseline(context.Background(), registered, deep); err != nil {
		t.Fatal(err)
	}
	if deepMeters[0].bytes != int64(len(base)) || deepMeters[1].bytes != 0 || deepMeters[2].bytes != int64(len(blank)) {
		t.Fatal("maintenance did not hash exactly the two immutable files")
	}
	t.Logf("maintenance full hash: base=%d template=%d time=%s", deepMeters[0].bytes, deepMeters[2].bytes, time.Since(started))
	chain, err := readFactoryChain(context.Background(), deep, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for index, diskIndex := range [2]int{0, 2} {
		record.Images[index] = chain.images[diskIndex]
	}
	active = append(active, make([]byte, 2*mib)...)
	le.PutUint64(active[activeInfo.BATOffset:], 4*mib|vhdx.PayloadBlockFullyPresent)
	for _, restore := range []bool{false, true} {
		started := time.Now()
		fast, meters := sources()
		chain, err := readFactoryChain(context.Background(), fast, &record, restore)
		if err != nil {
			t.Fatal(err)
		}
		metadata := [3]int64{meters[0].bytes, meters[1].bytes, meters[2].bytes}
		metaTime := time.Since(started)
		if metadata[0] <= 0 || metadata[0] > 2*mib || metadata[1] <= 0 || (metadata[2] > 0) != restore {
			t.Fatalf("unexpected metadata reads (restore=%v): %v", restore, metadata)
		}
		started = time.Now()
		for _, offset := range []int64{0, 2 * mib} {
			if _, err := chain.disks[1].ReadAt(make([]byte, 512), offset); err != nil {
				t.Fatal(err)
			}
		}
		if meters[0].bytes != metadata[0]+512 || meters[1].bytes != metadata[1]+512 || meters[2].bytes != metadata[2] {
			t.Fatal("unexpected effective active reads")
		}
		t.Logf("restore=%v base full-hash bytes=0 VHDX metadata bytes=%v time=%s; active reads base=%d child=%d time=%s", restore,
			metadata, metaTime, meters[0].bytes-metadata[0], meters[1].bytes-metadata[1], time.Since(started))
	}
	for _, offset := range []int{64 << 10, 128 << 10} {
		header := base[offset : offset+4096]
		header[32] ^= 1
		clear(header[4:8])
		le.PutUint32(header[4:], crc32.Checksum(header, crc32c))
	}
	fast, _ := sources()
	if _, err := readFactoryChain(context.Background(), fast, &record, false); err == nil {
		t.Fatal("accepted changed base")
	}
}

type meteredReader struct {
	io.ReaderAt
	bytes int64
}

func (reader *meteredReader) ReadAt(output []byte, offset int64) (int, error) {
	count, err := reader.ReaderAt.ReadAt(output, offset)
	reader.bytes += int64(count)
	return count, err
}

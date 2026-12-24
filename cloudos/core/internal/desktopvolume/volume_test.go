package desktopvolume

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

var enrolled = Profile{
	SystemID: "workstation", MachineUUID: "564d1234-1234-1234-1234-123456789abc",
	DiskGUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0", ESPPartUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1",
	OSPartUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee2", RepositoryUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee3",
	CloudBoot: "0002", WindowsBoot: "0006",
}

func TestEnrollmentRequiresExplicitNonConflictingIDs(t *testing.T) {
	if err := enrolled.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Profile){
		func(profile *Profile) { profile.SystemID = "../windows" },
		func(profile *Profile) { profile.MachineUUID = "" },
		func(profile *Profile) { profile.OSPartUUID = profile.ESPPartUUID },
		func(profile *Profile) { profile.WindowsBoot = "Windows Boot Manager" },
	} {
		profile := enrolled
		change(&profile)
		if err := profile.validate(); err == nil {
			t.Fatalf("accepted %+v", profile)
		}
	}
}

func node(kind, sub byte, data []byte) []byte {
	return append([]byte{kind, sub, byte(len(data) + 4), byte((len(data) + 4) >> 8)}, data...)
}

func utf16Bytes(text string) []byte {
	data := []byte{}
	for _, letter := range utf16.Encode([]rune(text + "\x00")) {
		data = binary.LittleEndian.AppendUint16(data, letter)
	}
	return data
}

func bootOption(label string, nodes ...[]byte) []byte {
	path := append(bytes.Join(nodes, nil), node(127, 255, nil)...)
	data := binary.LittleEndian.AppendUint32(nil, 1)
	data = binary.LittleEndian.AppendUint16(data, uint16(len(path)))
	return append(append(data, utf16Bytes(label)...), path...)
}

func TestFirmwareMatchesExactBootNumbersAndESP(t *testing.T) {
	esp := partition{Number: 3, Start: 2048, Sectors: 65536, UUID: enrolled.ESPPartUUID}
	hd := make([]byte, 38)
	binary.LittleEndian.PutUint32(hd, esp.Number)
	binary.LittleEndian.PutUint64(hd[4:], esp.Start)
	binary.LittleEndian.PutUint64(hd[12:], esp.Sectors)
	copy(hd[20:], []byte{0xaa, 0xaa, 0xaa, 0xaa, 0xbb, 0xbb, 0xcc, 0xcc, 0xdd, 0xdd, 0xee, 0xee, 0xee, 0xee, 0xee, 0xe1})
	hd[36], hd[37] = 2, 2
	cd := bootOption("EFI VMware Virtual SATA CDROM Drive (1.0)", node(1, 1, []byte{1, 0}), node(3, 18, make([]byte, 6)))
	win := append(bootOption("Windows Boot Manager", node(4, 1, hd), node(4, 4, utf16Bytes(`\EFI\Microsoft\Boot\bootmgfw.efi`))), []byte{0x42, 0x43, 0x44, 0xff, 0x01}...)
	variables := map[string][]byte{"BootCurrent": {2, 0}, "BootOrder": {2, 0, 5, 0, 6, 0}, "Boot0002": cd, "Boot0005": win, "Boot0006": win}
	read := func(name string) ([]byte, error) {
		if value, ok := variables[name]; ok {
			return value, nil
		}
		return nil, os.ErrNotExist
	}
	var written uint16
	if err := scheduleBoot(enrolled, esp, read, func(number uint16) error {
		written = number
		variables["BootNext"] = []byte{byte(number), byte(number >> 8)}
		return nil
	}); err != nil || written != 6 {
		t.Fatalf("scheduled %04X: %v", written, err)
	}
	if _, err := checkBoot(enrolled, esp, read, nil); err == nil {
		t.Fatal("accepted preexisting BootNext")
	}
	delete(variables, "BootNext")
	variables["Boot0002"] = win
	if _, err := checkBoot(enrolled, esp, read, nil); err == nil {
		t.Fatal("accepted a non-optical current entry")
	}
	variables["Boot0002"] = cd
	delete(variables, "Boot0006")
	if _, err := checkBoot(enrolled, esp, read, nil); err == nil {
		t.Fatal("fell back to duplicate label 0005")
	}
	variables["Boot0006"] = win
	esp.Start++
	if _, err := checkBoot(enrolled, esp, read, nil); err == nil {
		t.Fatal("accepted an ESP with different LBAs")
	}
	esp.Start--
	if err := scheduleBoot(enrolled, esp, read, func(uint16) error {
		variables["BootNext"] = []byte{5, 0}
		return nil
	}); err == nil {
		t.Fatal("accepted BootNext pointing to the unregistered duplicate")
	}
}

func TestRepositorySpaceTracksCompressedWrites(t *testing.T) {
	var output bytes.Buffer
	space := spaceWriter{Writer: &output, available: func() (uint64, error) { return reserveBytes + 8 - uint64(output.Len()), nil }}
	if _, err := space.Write([]byte("12345678")); err != nil {
		t.Fatal(err)
	}
	if _, err := space.Write([]byte("9")); !errors.Is(err, ErrRepositorySpace) || output.String() != "12345678" {
		t.Fatalf("reserve violated: %q, %v", &output, err)
	}
	var compressed bytes.Buffer
	snapshot := spaceWriter{Writer: &compressed, available: func() (uint64, error) { return reserveBytes + 8192 - uint64(compressed.Len()), nil }}
	if err := captureRaw(context.Background(), &snapshot, bytes.NewReader(make([]byte, 2<<20)), 2<<20, nil, nil); err != nil {
		t.Fatal(err)
	}
	if compressed.Len() == 0 || compressed.Len() >= 8192 {
		t.Fatalf("unexpected gzip size: %d", compressed.Len())
	}
}

func ntfsSnapshotFixture(size int) []byte {
	raw := make([]byte, size)
	copy(raw[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(raw[11:], 512)
	raw[13] = 8
	binary.LittleEndian.PutUint64(raw[40:], uint64(len(raw)/512-1))
	binary.LittleEndian.PutUint64(raw[48:], 4)
	binary.LittleEndian.PutUint64(raw[56:], 8)
	binary.LittleEndian.PutUint64(raw[72:], 1234)
	raw[510], raw[511] = 0x55, 0xaa
	copy(raw[len(raw)-512:], raw[:512])
	return raw
}

func TestVolumeSnapshotProgressAndV6RoundTrip(t *testing.T) {
	raw := ntfsSnapshotFixture(3 << 20)
	copy(raw[1<<20:], []byte("regular-file C: fixture payload"))
	identity, err := readNTFS(bytes.NewReader(raw), int64(len(raw)), 512)
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	space := spaceWriter{Writer: &compressed, available: func() (uint64, error) {
		return reserveBytes + 32<<10 - uint64(compressed.Len()), nil
	}}
	progress := make([]int64, 0, 4)
	flushed := false
	report := func(done, total int64) {
		if total != identity.Size || done < 0 || done > total {
			t.Fatalf("invalid raw progress: %d/%d", done, total)
		}
		if done == total && !flushed {
			t.Fatal("completed capture before flushing and checking the gzip member")
		}
		progress = append(progress, done)
	}
	finish := func() error {
		flushed = compressed.Len() > 0
		return space.check(0)
	}
	if err := captureRaw(t.Context(), space, bytes.NewReader(raw), identity.Size, report, finish); err != nil {
		t.Fatal(err)
	}
	if len(progress) != 4 || progress[0] != 0 || progress[1] != 1<<20 || progress[2] != 2<<20 || progress[3] != identity.Size {
		t.Fatalf("capture progress must count raw bytes, not the %d compressed bytes: %v", compressed.Len(), progress)
	}
	checksum := sha256.Sum256(compressed.Bytes())
	input := bytes.NewReader(compressed.Bytes())
	digest, err := validateSnapshot(t.Context(), input, hex.EncodeToString(checksum[:]), identity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var restored bytes.Buffer
	if err := applySnapshot(t.Context(), &restored, input, identity.Size, digest); err != nil || !bytes.Equal(restored.Bytes(), raw) || digest != sha256.Sum256(raw) {
		t.Fatalf("v6 volume round-trip failed: %v", err)
	}
}

func TestVolumeSnapshotFlushFailureDoesNotComplete(t *testing.T) {
	var compressed bytes.Buffer
	space := spaceWriter{Writer: &compressed, available: func() (uint64, error) { return reserveBytes + 1, nil }}
	raw := ntfsSnapshotFixture(2 << 20)
	report := func(done, total int64) {
		if done == total {
			t.Fatal("reported capture complete before a successful gzip flush")
		}
	}
	if err := captureRaw(t.Context(), space, bytes.NewReader(raw), int64(len(raw)), report, nil); !errors.Is(err, ErrRepositorySpace) || compressed.Len() != 0 {
		t.Fatalf("flush crossed the repository reserve: %v, %d bytes", err, compressed.Len())
	}
}

func TestRestorePreflightRejectsCorruptionAndSizeBeforeTargetWrite(t *testing.T) {
	raw := ntfsSnapshotFixture(64 << 10)
	identity, err := readNTFS(bytes.NewReader(raw), int64(len(raw)), 512)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(data []byte) []byte {
		var out bytes.Buffer
		writer := gzip.NewWriter(&out)
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	valid := encode(raw)
	corrupt := bytes.Clone(valid)
	corrupt[len(corrupt)-8] ^= 0xff
	foreign := bytes.Clone(raw)
	foreign[72]++
	foreignBackup := bytes.Clone(raw)
	foreignBackup[len(raw)-512+72]++
	for _, test := range []struct {
		name    string
		data    []byte
		badHash bool
	}{
		{"trailer", corrupt, false}, {"trailing byte", append(bytes.Clone(valid), 0), false},
		{"second member", append(bytes.Clone(valid), valid...), false}, {"short", encode(raw[:len(raw)-1]), false},
		{"expanded size", encode(append(bytes.Clone(raw), 0)), false}, {"sha", valid, true}, {"other NTFS", encode(foreign), false},
		{"other backup", encode(foreignBackup), false}, {"valid", valid, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sum := sha256.Sum256(test.data)
			if test.badHash {
				sum[0] ^= 1
			}
			var target bytes.Buffer
			input := bytes.NewReader(test.data)
			digest, err := validateSnapshot(context.Background(), input, hex.EncodeToString(sum[:]), identity)
			if err == nil {
				_, err = input.Seek(0, io.SeekStart)
				if err != nil {
					t.Fatal(err)
				}
				err = applySnapshot(context.Background(), &target, input, identity.Size, digest)
			}
			if test.name != "valid" {
				if err == nil || target.Len() != 0 {
					t.Fatalf("invalid capture reached target: %v, %d", err, target.Len())
				}
			} else if err != nil || !bytes.Equal(target.Bytes(), raw) || digest != sha256.Sum256(raw) {
				t.Fatalf("restore bytes/digest mismatch: %v", err)
			}
		})
	}
}

func TestOfflineProbeRechecksOnlyWithReadOnlyTools(t *testing.T) {
	checks := 0
	run := func(tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ntfs-3g.probe":
			if len(args) != 1 || args[0] != "--readonly" {
				t.Fatalf("probe flags %v", args)
			}
			checks++
		case "ntfsinfo":
			if checks > 1 {
				return []byte("Volume Flags: 0x0001 DIRTY\n"), nil
			}
			return []byte("Volume Flags: 0x0000\n"), nil
		case "ntfsls":
			return []byte("Windows\nhiberfil.sys\n"), nil
		default:
			return nil, errors.New("unexpected command")
		}
		return nil, nil
	}
	read := func(limit int, args ...string) ([]byte, error) {
		if len(args) == 1 && args[0] == "/hiberfil.sys" {
			return make([]byte, 4096), nil
		}
		return bytes.Repeat([]byte{0xff}, min(1<<16, limit)), nil
	}
	if err := checkNTFSClean(run, read); err != nil {
		t.Fatal(err)
	}
	if err := checkNTFSClean(run, read); err == nil || checks != 2 {
		t.Fatalf("second call did not recheck dirty state: %v, checks=%d", err, checks)
	}
	checks = 0
	if err := checkNTFSClean(run, func(_ int, _ ...string) ([]byte, error) { return append([]byte("hibr"), make([]byte, 4092)...), nil }); err == nil {
		t.Fatal("hibernated volume accepted")
	}
}

func TestCleanLogRejectsDirtyLatestRestartPage(t *testing.T) {
	log := journalFixture(journalFixtureAreaOffset)
	pages := journalFixturePages(log)
	first, second := pages[0][journalFixtureAreaOffset:], pages[1][journalFixtureAreaOffset:]
	binary.LittleEndian.PutUint64(second, 0x80541e)
	binary.LittleEndian.PutUint16(second[14:], 0)
	if cleanLog(log) {
		t.Fatal("accepted a clean but obsolete restart page")
	}
	binary.LittleEndian.PutUint64(first, 0x80541f)
	binary.LittleEndian.PutUint64(first[0x40+8:], 0x80541f)
	if !cleanLog(log) {
		t.Fatal("rejected the latest clean restart page")
	}
	pages[1][28] = 2
	if cleanLog(log) {
		t.Fatal("accepted an unsupported journal version")
	}
	if err := verifyEmptyJournal(bytes.NewReader([]byte{0xff, 0}), 3); err == nil {
		t.Fatal("accepted nonempty journal past the prefix")
	}
}

func TestInventoryRequiresUniqueBindingsAndSeparateRepository(t *testing.T) {
	disk := blockDevice{Kind: "disk", TableUUID: enrolled.DiskGUID, Table: "gpt", Number: "8:0"}
	esp := blockDevice{Kind: "part", PartUUID: enrolled.ESPPartUUID, PartType: espType, FS: "vfat", Number: "8:1"}
	system := blockDevice{Kind: "part", PartUUID: enrolled.OSPartUUID, PartType: basicDataType, Number: "8:3"}
	repo := blockDevice{Kind: "part", UUID: enrolled.RepositoryUUID, FS: "ext4", Number: "8:17"}
	devices := []blockDevice{disk, esp, system, repo}
	if _, err := matchDevices(enrolled, devices); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []blockDevice{disk, esp, system, repo} {
		if _, err := matchDevices(enrolled, append(append([]blockDevice{}, devices...), bad)); err == nil {
			t.Fatalf("accepted ambiguous device: %+v", bad)
		}
	}
	devices[2].Kind = "disk"
	if _, err := matchDevices(enrolled, devices); err == nil {
		t.Fatal("accepted whole disk as C:")
	}
}

func TestOfflineRejectsMountSwapOrHolder(t *testing.T) {
	const safeMount = "30 29 8:17 / /tci/systems rw - ext4 /dev/mock-repo rw\n"
	const noSwap = "Filename Type Size Used Priority\n"
	numbers := map[string]bool{"8:0": true, "8:3": true}
	lookup := func(path string) (string, error) {
		if path != "/dev/mock-swap" {
			return "", errors.New("unexpected swap path")
		}
		return "8:3", nil
	}
	if err := verifyOffline(safeMount, noSwap, numbers, false, lookup); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		mounts, swaps string
		holder        bool
	}{
		{safeMount + "31 29 8:3 / /mnt/windows rw - ntfs3 /dev/mock-windows rw\n", noSwap, false},
		{safeMount + "31 29 0:84 / /mnt/windows ro - fuseblk /dev/mock-swap ro\n", noSwap, false},
		{safeMount, noSwap + "/dev/mock-swap partition 100 0 0\n", false},
		{safeMount, noSwap, true},
	} {
		if err := verifyOffline(test.mounts, test.swaps, numbers, test.holder, lookup); err == nil {
			t.Fatalf("accepted active C: %+v", test)
		}
	}
}

func TestGPTAcceptsOEMGeometryButRejectsOverlappingC(t *testing.T) {
	const sector = 512
	// A sparse ReaderAt fixture: only the GPT metadata is requested.
	disk := make([]byte, 3*sector)
	header, table := disk[sector:2*sector], disk[2*sector:]
	putGUID := func(out []byte, uuid string) {
		raw, err := hex.DecodeString(strings.ReplaceAll(uuid, "-", ""))
		if err != nil {
			t.Fatal(err)
		}
		for index, source := range []int{3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15} {
			out[index] = raw[source]
		}
	}
	write := func(slot int, kind, uuid string, start, count uint64) {
		entry := table[slot*128:]
		putGUID(entry, kind)
		putGUID(entry[16:], uuid)
		binary.LittleEndian.PutUint64(entry[32:], start)
		binary.LittleEndian.PutUint64(entry[40:], start+count-1)
	}
	copy(header, "EFI PART")
	binary.LittleEndian.PutUint32(header[8:], 0x10000)
	binary.LittleEndian.PutUint32(header[12:], 92)
	binary.LittleEndian.PutUint64(header[24:], 1)
	binary.LittleEndian.PutUint64(header[32:], 147050495)
	binary.LittleEndian.PutUint64(header[40:], 34)
	binary.LittleEndian.PutUint64(header[48:], 147050462)
	putGUID(header[56:], enrolled.DiskGUID)
	binary.LittleEndian.PutUint64(header[72:], 2)
	binary.LittleEndian.PutUint32(header[80:], 4)
	binary.LittleEndian.PutUint32(header[84:], 128)
	stamp := func() {
		binary.LittleEndian.PutUint32(header[88:], crc32.ChecksumIEEE(table))
		clear(header[16:20])
		binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
	}
	write(0, espType, enrolled.ESPPartUUID, 2048, 200000)
	write(2, basicDataType, enrolled.OSPartUUID, 239616, 146810847)
	stamp()
	_, system, err := readGPT(bytes.NewReader(disk), 147050496*sector, sector, enrolled)
	if err != nil || system.Number != 3 || system.Start != 239616 {
		t.Fatalf("OEM geometry rejected: %+v %v", system, err)
	}
	write(3, basicDataType, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee4", 239000, 700)
	stamp()
	if _, _, err := readGPT(bytes.NewReader(disk), 147050496*sector, sector, enrolled); err == nil {
		t.Fatal("accepted overlapping data partition")
	}
}

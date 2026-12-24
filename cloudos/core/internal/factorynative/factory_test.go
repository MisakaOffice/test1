package factorynative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const profileFixture = `{"schemaVersion":1,"systemId":"factory-win","name":"工厂 Windows","machineUuid":"ac000101-abcd-1234-9876-000000000001","diskGuid":"ac000101-abcd-1234-9876-000000000002","espPartUuid":"ac000101-abcd-1234-9876-000000000003","cachePartUuid":"ac000101-abcd-1234-9876-000000000004","baseSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","blankSha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`

func fixtureProfile(t *testing.T) profile {
	t.Helper()
	result, err := parseProfile([]byte(profileFixture))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestProfileRejectsAmbiguousOrMissingEnrollment(t *testing.T) {
	fixtureProfile(t)
	for _, text := range []string{
		profileFixture + `{}`,
		strings.Replace(profileFixture, `"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`, 1),
		strings.Replace(profileFixture, `"schemaVersion":1`, `"SchemaVersion":1`, 1),
		strings.Replace(profileFixture, `"schemaVersion":1`, `"schemaVersion":2`, 1),
		strings.Replace(profileFixture, `"name":"工厂 Windows"`, `"name":null`, 1),
		strings.Replace(profileFixture, `"name":"工厂 Windows"`, `"name":"a\nb"`, 1),
		strings.Replace(profileFixture, `"systemId":"factory-win"`, `"systemId":"../system"`, 1),
		strings.Replace(profileFixture, `000000000004`, `000000000003`, 1),
		strings.Replace(profileFixture, strings.Repeat("a", 64), strings.Repeat("0", 64), 1),
		strings.Replace(profileFixture, strings.Repeat("a", 64), strings.Repeat("b", 64), 1),
		strings.Replace(profileFixture, `"name":"工厂 Windows",`, `"override":true,`, 1),
	} {
		if _, err := parseProfile([]byte(text)); err == nil {
			t.Errorf("accepted %s", text)
		}
	}
}

func TestOfflineChecksDoNotTreat0080AsGenerallyClean(t *testing.T) {
	registered := fixtureProfile(t)
	outer := ntfsIdentity{label: "WINCACHE", disk: registered.disk, partition: registered.cache}
	for _, fixture := range []struct {
		name, flags, version, names string
		identity                    ntfsIdentity
		journal, hiber              []byte
		failProbe, wantOK           bool
	}{
		{name: "enrolled outer", flags: "0x0080", identity: outer, wantOK: true},
		{name: "normal inner", flags: "0x0000", identity: ntfsIdentity{label: "Windows"}, wantOK: true},
		{name: "inner 0080", flags: "0x0080", identity: ntfsIdentity{label: "Windows"}},
		{name: "wrong partition", flags: "0x0080", identity: ntfsIdentity{label: "WINCACHE", disk: registered.disk, partition: registered.esp}},
		{name: "wrong disk", flags: "0x0080", identity: ntfsIdentity{label: "WINCACHE", disk: registered.esp, partition: registered.cache}},
		{name: "wrong label", flags: "0x0080", identity: ntfsIdentity{label: "Windows", disk: registered.disk, partition: registered.cache}},
		{name: "wrong format", flags: "0x0080", version: "3.0", identity: outer},
		{name: "probe refused", flags: "0x0080", identity: outer, failProbe: true},
		{name: "dirty", flags: "0x0001 DIRTY", identity: outer},
		{name: "dirty with 0080", flags: "0x0081 DIRTY", identity: outer},
		{name: "other flags", flags: "0x00a0", identity: outer},
		{name: "missing flags", identity: outer},
		{name: "hibernate", flags: "0x0080", identity: outer, names: "HiBeRfIl.SyS\n", hiber: []byte("hibr")},
		{name: "unknown hibernate", flags: "0x0080", identity: outer, names: "hiberfil.sys\n", hiber: []byte("what")},
		{name: "cleared hibernate", flags: "0x0080", identity: outer, names: "hiberfil.sys\n", hiber: make([]byte, 4096), wantOK: true},
		{name: "dirty log", flags: "0x0080", identity: outer, journal: journalFixture(1, 1, false)},
		{name: "cached log", flags: "0x0080", identity: outer, journal: journalFixture(2, 0, true)},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			version := fixture.version
			if version == "" {
				version = "3.1"
			}
			journal := fixture.journal
			if journal == nil {
				journal = journalFixture(1, 1, true)
			}
			var calls []string
			evidence := ntfsReader{
				probe: func() error {
					calls = append(calls, "probe")
					if fixture.failProbe {
						return errors.New("refused")
					}
					return nil
				},
				info: func() ([]byte, error) {
					return fmt.Appendf(nil, "Volume Flags: %s\nVolume Version: %s\n", fixture.flags, version), nil
				},
				list: func() ([]byte, error) { return []byte(fixture.names), nil },
				hiber: func(name string) ([]byte, error) {
					if !strings.EqualFold(name, "hiberfil.sys") {
						t.Fatalf("unexpected lookup %q", name)
					}
					calls = append(calls, "hiber")
					return fixture.hiber, nil
				},
				journal: func() (journalRead, error) {
					calls = append(calls, "journal")
					return journalRead{prefix: journal, size: fixtureJournalSize}, nil
				},
			}
			if _, err := verifyNTFS(registered, fixture.identity, evidence); (err == nil) != fixture.wantOK {
				t.Fatalf("verifyNTFS: %v", err)
			}
			if fixture.wantOK && (calls[0] != "probe" || calls[len(calls)-1] != "journal") {
				t.Fatalf("missing independent evidence: %v", calls)
			}
		})
	}
}

const fixtureJournalSize = 64 << 20

func journalFixture(major, minor uint16, clean bool) []byte {
	const pageSize = 4096
	data := make([]byte, 64<<10)
	for index := range 2 {
		page := data[index*pageSize : (index+1)*pageSize]
		copy(page, "RSTR")
		le.PutUint16(page[4:], 30)
		le.PutUint16(page[6:], 9)
		le.PutUint32(page[16:], pageSize)
		le.PutUint32(page[20:], pageSize)
		le.PutUint16(page[24:], 48)
		le.PutUint16(page[26:], minor)
		le.PutUint16(page[28:], major)
		le.PutUint16(page[30:], uint16(index+100))
		for offset := 510; offset < len(page); offset += 512 {
			le.PutUint16(page[offset:], uint16(index+100))
		}
		area := page[48:]
		le.PutUint64(area, uint64(index)+1024)
		le.PutUint16(area[8:], 1)
		le.PutUint16(area[10:], 0xffff)
		if clean && index == 1 {
			le.PutUint16(area[14:], 2)
		}
		le.PutUint32(area[16:], uint32(67-bits.Len64(fixtureJournalSize)))
		le.PutUint16(area[20:], 48+160)
		le.PutUint16(area[22:], 48)
		le.PutUint64(area[24:], fixtureJournalSize)
		le.PutUint16(area[36:], 48)
		le.PutUint16(area[38:], 64)
		client := area[48:]
		le.PutUint16(client[16:], 0xffff)
		le.PutUint16(client[18:], 0xffff)
		le.PutUint32(client[28:], 8)
		copy(client[32:], "N\x00T\x00F\x00S\x00")
	}
	return data
}

func TestJournalRejectsTornConflictingAndPartiallyEmptyLogs(t *testing.T) {
	clean := journalFixture(1, 1, true)
	if err := checkJournal(journalRead{prefix: clean, size: fixtureJournalSize}); err != nil {
		t.Fatal(err)
	}
	for name, tweak := range map[string]func([]byte){
		"torn elder":         func(data []byte) { data[510] ^= 1 },
		"unknown flags":      func(data []byte) { data[4096+48+14] = 0x80 },
		"unknown version":    func(data []byte) { data[4096+28] = 9 },
		"equal LSN conflict": func(data []byte) { copy(data[4096+48:4096+56], data[48:56]) },
		"wrong client":       func(data []byte) { data[4096+96+32] = 'X' },
	} {
		t.Run(name, func(t *testing.T) {
			data := bytes.Clone(clean)
			tweak(data)
			if err := checkJournal(journalRead{prefix: data, size: fixtureJournalSize}); err == nil {
				t.Fatal("accepted invalid journal")
			}
		})
	}
	empty := bytes.Repeat([]byte{0xff}, 64<<10)
	if err := checkJournal(journalRead{prefix: empty, size: fixtureJournalSize}); err == nil {
		t.Fatal("treated a prefix of 0xff as proof of a fully empty log")
	}
	if err := checkJournal(journalRead{prefix: empty, size: fixtureJournalSize, allFF: true}); err != nil {
		t.Fatal(err)
	}
}

func fixtureGUID(t *testing.T, id string) vhdx.GUID {
	t.Helper()
	guid, err := vhdx.ParseGUID(id)
	if err != nil {
		t.Fatal(err)
	}
	return guid
}

func TestWorkflowOnlySchedulesAfterSuccessfulCleanup(t *testing.T) {
	for _, fixture := range []struct {
		command, fail string
		want          []string
	}{
		{"status", "", []string{"identity", "status-seal"}},
		{"status", "status-seal", []string{"identity", "status-seal"}},
		{"keep", "", []string{"identity", "inspect", "offline", "schedule"}},
		{"restore", "", []string{"identity", "inspect", "offline", "replace", "schedule"}},
		{"keep", "offline", []string{"identity", "inspect", "offline"}},
		{"restore", "replace", []string{"identity", "inspect", "offline", "replace"}},
		{"keep", "unsealed", []string{"identity", "inspect", "offline"}},
		{"keep", "schedule", []string{"identity", "inspect", "offline", "schedule"}},
		{"seal", "", []string{"identity", "inspect", "seal"}},
		{"seal", "seal", []string{"identity", "inspect", "seal"}},
		{"restore", "scheduled", []string{"identity"}},
		{"restore", "", []string{"identity"}},
	} {
		t.Run(fixture.command+fixture.fail+fmt.Sprint(len(fixture.want)), func(t *testing.T) {
			var calls []string
			call := func(name string) error {
				calls = append(calls, name)
				if fixture.fail == name {
					return errors.New("fixture failure")
				}
				return nil
			}
			ops := actions{
				identify: func(context.Context) (identity, error) {
					result := identity{windowsBoot: 11}
					if fixture.fail == "scheduled" {
						result.next = new(uint16(4))
					}
					if fixture.command == "restore" && len(fixture.want) == 1 && fixture.fail == "" {
						result.cacheBusy = true
					}
					return result, call("identity")
				},
				inspectESP: func(context.Context, identity) error { return call("inspect") },
				statusSeal: func(identity) error {
					if err := call("status-seal"); err != nil {
						return errors.New("offline maintenance: seal missing")
					}
					return nil
				},
				inspect: func(context.Context, identity, bool) (inspection, error) {
					checked := inspection{}
					if fixture.fail != "unsealed" {
						checked.sealGeneration = strings.Repeat("a", 64)
					}
					return checked, call("offline")
				},
				seal:     func(context.Context, identity) (string, error) { return strings.Repeat("a", 64), call("seal") },
				replace:  func(context.Context, identity, inspection) (string, error) { return "saved.vhdx", call("replace") },
				schedule: func(context.Context, identity) error { return call("schedule") },
			}
			result, err := runWorkflow(context.Background(), fixture.command, profile{}, ops)
			wantOK := fixture.fail == "" && !(fixture.command == "restore" && len(fixture.want) == 1)
			if (err == nil) != wantOK || !reflect.DeepEqual(calls, fixture.want) {
				t.Fatalf("result=%+v err=%v calls=%v want=%v", result, err, calls, fixture.want)
			}
			if wantOK && (result.BootNext != "" && result.BootNext != "000B" || (fixture.command == "keep" || fixture.command == "restore") && result.BootNext != "000B") {
				t.Fatalf("unexpected boot target: %+v", result)
			}
			if (fixture.fail == "unsealed" || fixture.fail == "status-seal") && (err == nil || !strings.Contains(err.Error(), "maintenance")) {
				t.Fatalf("unsealed request did not require maintenance: %v", err)
			}
			wire, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if wantOK && fixture.command == "status" && (result.SchemaVersion != 1 || result.Verification != "identity" || bytes.Contains(wire, []byte("sealGeneration"))) {
				t.Fatalf("invalid status result: %+v", result)
			}
			if wantOK && (fixture.command == "keep" || fixture.command == "restore") && (result.SchemaVersion != 2 || result.Verification != "sealed-metadata" || !bytes.Contains(wire, []byte(`"sealGeneration":"`+strings.Repeat("a", 64)+`"`))) {
				t.Fatalf("invalid handoff result: %+v", result)
			}
		})
	}
}

func TestRestorePreservesExactOldFileAndInstallsVerifiedBytes(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	old := []byte("old working data")
	template := []byte("pristine data")
	if err := root.WriteFile(activeName, old, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := root.Stat(activeName)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := replaceActive(context.Background(), root, before, bytes.NewReader(template), int64(len(template)), sumBytes(template), func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	saved, err := root.Stat(backup)
	if err != nil || !os.SameFile(before, saved) {
		t.Fatalf("old file identity lost: %v", err)
	}
	actual, err := root.ReadFile(activeName)
	if err != nil || !bytes.Equal(actual, template) {
		t.Fatalf("replacement %q: %v", actual, err)
	}
	actual, err = root.ReadFile(backup)
	if err != nil || !bytes.Equal(actual, old) {
		t.Fatalf("backup %q: %v", actual, err)
	}
	if err := restoreIdle(root); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedRestoreCannotBeTreatedAsIdle(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile(activeName, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := root.Stat(activeName)
	if err != nil {
		t.Fatal(err)
	}
	_, err = replaceActive(context.Background(), root, before, strings.NewReader("short"), 100, sumBytes([]byte("long")), func() error { return nil })
	if err == nil || restoreIdle(root) == nil {
		t.Fatal("partial restore was not blocked")
	}
	if current, err := os.ReadFile(filepath.Join(dir, activeName)); err != nil || string(current) != "old" {
		t.Fatalf("active changed: %q, %v", current, err)
	}
}

type countedTemplate struct {
	*bytes.Reader
	reads int
}

func (source *countedTemplate) ReadAt(data []byte, offset int64) (int, error) {
	source.reads++
	return source.Reader.ReadAt(data, offset)
}

func TestRestoreCopiesTemplateInBoundedLargeTransfers(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile(activeName, []byte("working child"), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := root.Stat(activeName)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{0x7b}, 4<<20)
	source := &countedTemplate{Reader: bytes.NewReader(data)}
	if _, err := replaceActive(context.Background(), root, old, source, int64(len(data)), sumBytes(data), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if source.reads > 4 {
		t.Fatalf("4 MiB restore required %d template reads; expected at most four", source.reads)
	}
}

func TestDigestChecksWholeReaderAndLength(t *testing.T) {
	data := []byte("headers:contents")
	expected := sumBytes(data)
	if err := verifyDigest(context.Background(), bytes.NewReader(data), int64(len(data)), expected); err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	for _, size := range []int64{int64(len(data)), int64(len(data) + 1)} {
		if err := verifyDigest(context.Background(), bytes.NewReader(data), size, expected); err == nil {
			t.Fatal("accepted changed or truncated payload")
		}
	}
}

func TestReadOnlyNBDServesExactBytesAndRefusesWrites(t *testing.T) {
	makeRequest := func(command uint32, offset uint64, count uint32) []byte {
		var request [28]byte
		be.PutUint32(request[:], 0x25609513)
		be.PutUint32(request[4:], command)
		copy(request[8:], "req10001")
		be.PutUint64(request[16:], offset)
		be.PutUint32(request[24:], count)
		return request[:]
	}
	for _, fixture := range []struct {
		command, count uint32
		offset         uint64
		want           string
	}{
		{0, 3, 1, "bcd"}, {0, 4, 4, ""}, {1, 1, 0, ""},
	} {
		view := io.NewSectionReader(strings.NewReader("abcdef"), 0, 6)
		var output bytes.Buffer
		_ = serveReadOnly(bytes.NewReader(makeRequest(fixture.command, fixture.offset, fixture.count)), &output, view)
		if output.Len() < 16 || be.Uint32(output.Bytes()) != 0x67446698 || string(output.Bytes()[8:16]) != "req10001" ||
			(be.Uint32(output.Bytes()[4:]) == 0) != (fixture.want != "") || string(output.Bytes()[16:]) != fixture.want {
			t.Fatalf("unexpected NBD response for %v: %x", fixture, output.Bytes())
		}
	}
}

package factorynative

import (
	"bytes"
	"errors"
	"hash/crc32"
	"io/fs"
	"strings"
	"testing"
)

func TestGPTRequiresMatchingBackupCRCAndPartitionIDs(t *testing.T) {
	registered := fixtureProfile(t)
	image := gptFixture(t, registered)
	got, err := readGPT(bytes.NewReader(image), uint64(len(image)), 512)
	if err != nil || validateOuter(registered, got) != nil {
		t.Fatalf("read GPT: %+v, %v", got, err)
	}
	for _, offset := range []int{0x1fe, 512 + 16, 1024 + 64, len(image) - 512 + 56, len(image) - 1024 + 64} {
		data := bytes.Clone(image)
		data[offset] ^= 1
		if _, err := readGPT(bytes.NewReader(data), uint64(len(data)), 512); err == nil {
			t.Fatalf("accepted corrupt GPT at %d", offset)
		}
	}
	registered.cache = registered.esp
	if validateOuter(registered, got) == nil {
		t.Fatal("accepted a different P4")
	}
}

func gptFixture(t *testing.T, registered profile) []byte {
	t.Helper()
	const sector, size = 512, 4 << 20
	const last = size/sector - 1
	data := make([]byte, size)
	data[0x1be+4] = 0xee
	le.PutUint32(data[0x1be+8:], 1)
	le.PutUint32(data[0x1be+12:], last)
	le.PutUint16(data[510:], 0xaa55)
	table := make([]byte, 128*128)
	for index, kind := range []string{espType, msrType, linuxType, basicType} {
		entry := table[index*128:]
		id := [...]string{registered.esp.String(), "bc000101-abcd-1234-9876-000000000002", "bc000101-abcd-1234-9876-000000000003", registered.cache.String()}[index]
		partitionID := fixtureGUID(t, id)
		partitionType := fixtureGUID(t, kind)
		copy(entry, partitionType[:])
		copy(entry[16:], partitionID[:])
		le.PutUint64(entry[32:], 1024+uint64(index)*1024)
		le.PutUint64(entry[40:], 1024+uint64(index+1)*1024-1)
	}
	for _, location := range []struct{ current, other, entries uint64 }{{1, last, 2}, {last, 1, last - 32}} {
		header := data[location.current*sector:]
		copy(header, "EFI PART")
		le.PutUint32(header[8:], 0x10000)
		le.PutUint32(header[12:], 92)
		le.PutUint64(header[24:], location.current)
		le.PutUint64(header[32:], location.other)
		le.PutUint64(header[40:], 34)
		le.PutUint64(header[48:], last-33)
		copy(header[56:], registered.disk[:])
		le.PutUint64(header[72:], location.entries)
		le.PutUint32(header[80:], 128)
		le.PutUint32(header[84:], 128)
		le.PutUint32(header[88:], crc32.ChecksumIEEE(table))
		le.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		copy(data[location.entries*sector:], table)
	}
	return data
}

func bootFixture(part partition, path string) []byte {
	hd := []byte{4, 1, 42, 0}
	hd = le.AppendUint32(hd, part.number)
	hd = le.AppendUint64(hd, part.first)
	hd = le.AppendUint64(hd, part.count)
	hd = append(hd, part.id[:]...)
	hd = append(hd, 2, 2)
	text := encodeEFI(path + "\x00")
	device := append(hd, 4, 4)
	device = le.AppendUint16(device, uint16(4+len(text)))
	device = append(device, text...)
	device = append(device, 0x7f, 0xff, 4, 0)
	option := le.AppendUint16([]byte{1, 0, 0, 0}, uint16(len(device)))
	option = append(option, encodeEFI("untrusted description\x00")...)
	return append(option, device...)
}

func TestEFIRequiresExactDevicePathAndReadback(t *testing.T) {
	esp := partition{number: 1, first: 2048, count: 1024, id: fixtureProfile(t).esp}
	option := bootFixture(esp, windowsEFI)
	store := &efiFixture{vars: map[string][]byte{
		"Boot0001": bootFixture(esp, `\EFI\Debian\shimx64.efi`), "Boot0002": option,
		"BootCurrent": {1, 0}, "BootOrder": {1, 0, 2, 0},
	}}
	for _, changed := range []partition{{1, 2049, 1024, esp.id, esp.kind}, {1, 2048, 1023, esp.id, esp.kind}, {2, 2048, 1024, esp.id, esp.kind}} {
		if matchesWindowsOption(option, changed) {
			t.Fatalf("matched wrong geometry: %+v", changed)
		}
	}
	if !matchesWindowsOption(option, esp) || matchesWindowsOption(bootFixture(esp, windowsEFI+".bak"), esp) {
		t.Fatal("Windows path match is not exact")
	}
	store.vars["Boot0003"] = option
	if _, err := inspectFirmware(store, esp); err == nil {
		t.Fatal("ambiguous Windows option was accepted")
	}
	delete(store.vars, "Boot0003")
	checked, err := inspectFirmware(store, esp)
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduleFirmware(store, esp, checked); err != nil || !bytes.Equal(store.vars["BootNext"], []byte{2, 0}) || store.writes != 1 {
		t.Fatalf("schedule: %v (%v)", err, store.vars["BootNext"])
	}
	if err := scheduleFirmware(store, esp, checked); err == nil || store.writes != 1 {
		t.Fatal("existing BootNext was overwritten")
	}
	delete(store.vars, "BootNext")
	store.afterWrite = func() { store.vars["BootNext"] = []byte{3, 0} }
	if err := scheduleFirmware(store, esp, checked); err == nil || !strings.Contains(err.Error(), "readback") {
		t.Fatalf("BootNext readback mismatch not reported: %v", err)
	}
	delete(store.vars, "BootNext")
	store.afterWrite = func() { store.vars["BootOrder"] = []byte{2, 0, 1, 0} }
	if err := scheduleFirmware(store, esp, checked); err == nil {
		t.Fatal("BootOrder drift was not detected")
	}
}

type efiFixture struct {
	vars       map[string][]byte
	writes     int
	afterWrite func()
}

func (store *efiFixture) read(name string) ([]byte, error) {
	if value, ok := store.vars[name]; ok {
		return bytes.Clone(value), nil
	}
	return nil, fs.ErrNotExist
}

func (store *efiFixture) names() ([]string, error) {
	var result []string
	for name := range store.vars {
		result = append(result, name)
	}
	return result, nil
}

func (store *efiFixture) createNext(value uint16) error {
	if _, ok := store.vars["BootNext"]; ok {
		return errors.New("already exists")
	}
	store.writes++
	store.vars["BootNext"] = le.AppendUint16(nil, value)
	if store.afterWrite != nil {
		store.afterWrite()
	}
	return nil
}

func (store *efiFixture) createVendor(name, guid string, data []byte) error {
	key := name + "-" + guid
	if _, ok := store.vars[key]; ok {
		return errors.New("already exists")
	}
	store.writes++
	store.vars[key] = bytes.Clone(data)
	return nil
}

func (store *efiFixture) deleteVendor(name, guid string) error {
	key := name + "-" + guid
	if _, ok := store.vars[key]; !ok {
		return fs.ErrNotExist
	}
	delete(store.vars, key)
	return nil
}

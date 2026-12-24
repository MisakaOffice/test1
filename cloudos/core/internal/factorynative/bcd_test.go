package factorynative

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestBCDRejectsWrongDefaultDeviceAndOverride(t *testing.T) {
	registered := fixtureProfile(t)
	loader := "{ac000201-abcd-1234-9876-000000000123}"
	manager := make([]byte, 88)
	le.PutUint32(manager[16:], 6)
	le.PutUint32(manager[24:], 72)
	copy(manager[32:], registered.esp[:])
	copy(manager[56:], registered.disk[:])
	device := append(make([]byte, 176), encodeEFI(`\CloudOS\Systems\Windows-factory\active.vhdx`+"\x00")...)
	for offset, value := range map[int]uint32{16: 6, 24: uint32(len(device) - 16), 48: 6, 80: uint32(len(device) - 72), 88: 5, 92: 1, 96: uint32(len(device) - 92), 100: 5, 104: 6, 112: 72} {
		le.PutUint32(device[offset:], value)
	}
	copy(device[32:], registered.esp[:])
	copy(device[56:], registered.cache[:])
	copy(device[120:], registered.cache[:])
	copy(device[144:], registered.disk[:])
	values := map[string]bcdValue{
		managerID + "23000003": {1, encodeEFI(loader + "\x00")},
		managerID + "24000001": {7, encodeEFI(loader + "\x00\x00")},
		managerID + "12000002": {1, encodeEFI(windowsEFI + "\x00")},
		managerID + "11000001": {3, manager},
		loader + "12000002":    {1, encodeEFI(`\Windows\System32\winload.efi` + "\x00")},
		loader + "22000002":    {1, encodeEFI(`\Windows` + "\x00")},
		loader + "11000001":    {3, device},
		loader + "21000001":    {3, device},
	}
	read := func(object, field string) (bcdValue, error) {
		if value, ok := values[object+field]; ok {
			return value, nil
		}
		return bcdValue{}, fs.ErrNotExist
	}
	if err := checkBCD(registered, read); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"11000001", "21000001"} {
		for _, path := range []string{`\CloudOS\Boot\active.vhdx`, `\CloudOS\Systems\Windows-123\active.vhdx`, `\CloudOS\Systems\Windows-factory\base.vhdx`} {
			other := append(append([]byte(nil), device[:176]...), encodeEFI(path+"\x00")...)
			le.PutUint32(other[24:], uint32(len(other)-16))
			le.PutUint32(other[80:], uint32(len(other)-72))
			le.PutUint32(other[96:], uint32(len(other)-92))
			values[loader+field] = bcdValue{3, other}
			if err := checkBCD(registered, read); err == nil {
				t.Fatalf("accepted %s pointing at %s", field, path)
			}
		}
		values[loader+field] = bcdValue{3, device}
	}
	t.Run("rebind a trusted offline template to the target", func(t *testing.T) {
		target := registered
		target.disk, _ = vhdx.NewGUID()
		target.esp, _ = vhdx.NewGUID()
		target.cache, _ = vhdx.NewGUID()
		clone := make(map[string]bcdValue)
		for name, value := range values {
			clone[name] = bcdValue{value.kind, append([]byte(nil), value.data...)}
		}
		readClone := func(object, field string) (bcdValue, error) {
			if value, ok := clone[object+field]; ok {
				return value, nil
			}
			return bcdValue{}, fs.ErrNotExist
		}
		if err := rebindBCD(registered, target, readClone); err != nil {
			t.Fatal(err)
		}
		if checkBCD(target, readClone) != nil || checkBCD(registered, readClone) == nil {
			t.Fatal("offline BCD is not bound exclusively to target GPT")
		}
		if err := rebindBCD(registered, target, readClone); err == nil {
			t.Fatal("accepted a template that did not match its declared identities")
		}
	})
	managerPath := managerID + "12000002"
	for _, test := range []struct {
		name, suffix string
		valid        bool
	}{
		{"extra NUL", "\x00\x00", true},
		{"missing terminator", "", false},
		{"extra string", "\x00different.efi\x00", false},
		{"excess padding", "\x00\x00\x00", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := values[managerPath]
			defer func() { values[managerPath] = original }()
			values[managerPath] = bcdValue{1, encodeEFI(windowsEFI + test.suffix)}
			if err := checkBCD(registered, read); (err == nil) != test.valid {
				t.Fatalf("manager path with suffix %q: %v", test.suffix, err)
			}
		})
	}
	for _, key := range []string{managerID + "24000002", managerID + "24000007"} {
		values[key] = bcdValue{7, encodeEFI(loader + "\x00\x00")}
		if err := checkBCD(registered, read); err == nil {
			t.Fatal("accepted an override")
		}
		delete(values, key)
	}
	device[120] ^= 1
	if err := checkBCD(registered, read); err == nil {
		t.Fatal("accepted wrong P4 device")
	}
}

func TestActiveBCDLocateExBindsPathAndPartition(t *testing.T) {
	registered := fixtureProfile(t)
	for _, locate := range []uint32{0x12000002, 0x22000002} {
		device := append(make([]byte, 190), encodeEFI(`\CloudOS\Systems\Windows-factory\active.vhdx`+"\x00")...)
		for offset, value := range map[int]uint32{
			16: 8, 24: uint32(len(device) - 16), 36: locate, 40: 30,
			54: uint32(len(device) - 46), 62: 6, 94: uint32(len(device) - 86),
			102: 5, 106: 1, 110: uint32(len(device) - 106), 114: 5, 118: 6, 126: 72,
		} {
			le.PutUint32(device[offset:], value)
		}
		copy(device[134:], registered.cache[:])
		copy(device[158:], registered.disk[:])
		if !activeBCDDevice(device, registered, locate) {
			t.Fatalf("rejected a bound LocateEx record for element %#x", locate)
		}
		for _, offset := range []int{0, 16, 24, 36, 40, 54, 62, 94, 102, 106, 110, 114, 118, 126, 134, 158, 190} {
			device[offset] ^= 1
			if activeBCDDevice(device, registered, locate) {
				t.Fatalf("accepted LocateEx with altered byte at offset %d", offset)
			}
			device[offset] ^= 1
		}
	}
}

func TestHiveRejectsDirtyHeaderOrInvalidCell(t *testing.T) {
	data := make([]byte, 8192)
	copy(data, "regf")
	le.PutUint32(data[4:], 1)
	le.PutUint32(data[8:], 2)
	if _, err := openHive(data); err == nil {
		t.Fatal("accepted a BCD needing replay")
	}
	hive := bcdHive{cells: map[uint32][]byte{32: []byte("nk")}}
	if _, err := hive.key(32); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatal("invalid hive cell was treated as missing")
	}
}

func TestOperatorSuppliedBCD(t *testing.T) {
	path, profilePath := os.Getenv("FACTORY_TEST_BCD"), os.Getenv("FACTORY_TEST_BCD_PROFILE")
	if path == "" && profilePath == "" {
		t.Skip("set FACTORY_TEST_BCD and FACTORY_TEST_BCD_PROFILE to exported BCD and enrollment files")
	}
	if path == "" || profilePath == "" {
		t.Fatal("FACTORY_TEST_BCD and FACTORY_TEST_BCD_PROFILE must be set together")
	}
	profileBytes, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := parseProfile(profileBytes)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hive, err := openHive(data)
	if err != nil {
		t.Fatalf("openHive: %v", err)
	}
	t.Logf("openHive accepted %d bytes", len(data))
	if err := checkBCD(registered, hive.readElement); err != nil {
		t.Fatalf("checkBCD: %v", err)
	}
}

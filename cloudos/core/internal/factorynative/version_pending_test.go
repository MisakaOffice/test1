package factorynative

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestOperatorSuppliedWindowsPendingHives(t *testing.T) {
	directory := os.Getenv("FACTORY_TEST_WINDOWS_HIVES")
	if directory == "" {
		t.Skip("set FACTORY_TEST_WINDOWS_HIVES to the directory with exported SYSTEM and SOFTWARE files")
	}
	err := checkVersionPendingHives(func(name string, limit int) (bcdHive, error) {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil || len(data) > limit {
			return bcdHive{}, fmt.Errorf("cannot read bounded %s: %v", name, err)
		}
		return openVersionWindowsHive(data)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWindowsHiveUsesDeclaredStableStorage(t *testing.T) {
	const block = 4096
	data := make([]byte, 3*block)
	copy(data, "regf")
	for offset, value := range map[int]uint32{4: 112, 8: 112, 20: 1, 24: 5, 32: 1, 36: 32, 40: block, 44: 1} {
		le.PutUint32(data[offset:], value)
	}
	copy(data[block:], "hbin")
	le.PutUint32(data[block+8:], block)
	le.PutUint32(data[block+32:], ^uint32(79))
	copy(data[block+36:], "nk")
	le.PutUint32(data[block+36+24:], 1)
	le.PutUint32(data[block+36+32:], 0x80000020)
	le.PutUint32(data[block+112:], block-112)
	data[2*block] = 0xff
	seal := func() {
		var sum uint32
		for offset := 0; offset < 508; offset += 4 {
			sum ^= le.Uint32(data[offset:])
		}
		le.PutUint32(data[508:], sum)
	}
	seal()
	if _, err := openVersionWindowsHive(data); err != nil {
		t.Fatalf("valid stable storage, with trailing allocation and volatile children: %v", err)
	}
	for _, tc := range []struct {
		offset int
		value  uint32
	}{{4, 113}, {36, block + 32}, {40, block * 3}, {40, block - 1}, {block + 8, 2 * block}, {508, 0}} {
		previous := le.Uint32(data[tc.offset:])
		le.PutUint32(data[tc.offset:], tc.value)
		if tc.offset != 508 {
			seal()
		}
		if _, err := openVersionWindowsHive(data); err == nil {
			t.Errorf("accepted invalid field at offset %d", tc.offset)
		}
		le.PutUint32(data[tc.offset:], previous)
		seal()
	}
}

package linuxroot

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestReadonlyLayerRequiresCleanExt4(t *testing.T) {
	for _, tc := range []struct {
		magic, state uint16
		features     uint32
		valid        bool
	}{{0xef53, 1, 0x42, true}, {0xef53, 3, 0x42, false}, {0xef53, 0, 0x42, false}, {0xef53, 1, 0x46, false}, {0xef53, 1, 2, false}, {0, 1, 0x42, false}} {
		data := make([]byte, 2048)
		binary.LittleEndian.PutUint16(data[1024+56:], tc.magic)
		binary.LittleEndian.PutUint16(data[1024+58:], tc.state)
		binary.LittleEndian.PutUint32(data[1024+96:], tc.features)
		if err := CheckCleanExt4(bytes.NewReader(data)); (err == nil) != tc.valid {
			t.Errorf("superblock %+v: %v", tc, err)
		}
	}
	if CheckCleanExt4(bytes.NewReader(nil)) == nil {
		t.Fatal("accepted truncated filesystem")
	}
}

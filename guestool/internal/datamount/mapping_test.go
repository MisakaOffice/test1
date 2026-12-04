package datamount

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func TestCleanupMountRequestIncludesExactLetterVolumeAndUniqueID(t *testing.T) {
	unique := []byte{3, 8, 0, 9, 0}
	target := `\Device\HarddiskVolume90`
	request, err := removeMountRequest(target, unique)
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range [][]byte{utf16Field(`\DosDevices\D:`), unique, utf16Field(target)} {
		field := request[8*index:]
		offset := int(binary.LittleEndian.Uint32(field))
		size := int(binary.LittleEndian.Uint16(field[4:]))
		if offset < 24 || offset%2 != 0 || size != len(want) || !bytes.Equal(request[offset:offset+size], want) {
			t.Fatalf("wrong mount request field %d", index)
		}
	}
	if _, err := removeMountRequest(target, nil); err == nil {
		t.Fatal("unconditional delete request accepted")
	}
}

func utf16Field(value string) []byte {
	var data []byte
	for _, unit := range utf16.Encode([]rune(value)) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return data
}

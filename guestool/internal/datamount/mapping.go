package datamount

import (
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"
)

func isDiskVolumeDevice(target string) bool {
	digits, ok := strings.CutPrefix(target, `\Device\HarddiskVolume`)
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

func removeMountRequest(target string, unique []byte) ([]byte, error) {
	if !isDiskVolumeDevice(target) || len(target) > 128 || len(unique) == 0 || len(unique) > 4096 {
		return nil, errors.New("refusing mount point deletion without the exact device name and unique ID")
	}
	unicodeBytes := func(value string) []byte {
		var data []byte
		for _, unit := range utf16.Encode([]rune(value)) {
			data = binary.LittleEndian.AppendUint16(data, unit)
		}
		return data
	}
	input := make([]byte, 24)
	for index, value := range [][]byte{unicodeBytes(`\DosDevices\D:`), unique, unicodeBytes(target)} {
		if len(input)%2 != 0 {
			input = append(input, 0)
		}
		field := input[8*index:]
		binary.LittleEndian.PutUint32(field, uint32(len(input)))
		binary.LittleEndian.PutUint16(field[4:], uint16(len(value)))
		input = append(input, value...)
	}
	return input, nil
}

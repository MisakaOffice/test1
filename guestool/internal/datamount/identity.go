package datamount

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"clouddesktop/guestool/internal/vhdhandoff"
	"clouddesktop/guestool/internal/vhdx"
)

var pathComponent = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
var reservedComponent = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])$`)

func safeComponent(value string) bool {
	return pathComponent.MatchString(value) && !reservedComponent.MatchString(value)
}

type configuration struct {
	cachePARTUUID string
	key           []byte
}

func parseConfig(data []byte) (configuration, error) {
	invalid := errors.New("invalid datamount configuration: expected cache_partuuid and a nonzero 32-byte key_hex")
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') || len(data) > vhdhandoff.MaxBytes {
		return configuration{}, invalid
	}
	fields := make(map[string]string)
	for decoder.More() {
		field, err := decoder.Token()
		name, ok := field.(string)
		if err != nil || !ok || (name != "cache_partuuid" && name != "key_hex") {
			return configuration{}, invalid
		}
		if _, exists := fields[name]; exists {
			return configuration{}, invalid
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return configuration{}, invalid
		}
		fields[name] = value
	}
	if last, err := decoder.Token(); err != nil || last != json.Delim('}') {
		return configuration{}, invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return configuration{}, invalid
	}
	key, err := hex.DecodeString(fields["key_hex"])
	if err != nil || len(key) != 32 || bytes.Equal(key, make([]byte, 32)) || !vhdhandoff.ValidUUID(fields["cache_partuuid"]) {
		return configuration{}, invalid
	}
	return configuration{cachePARTUUID: fields["cache_partuuid"], key: key}, nil
}

const physicalDrivePrefix = `\\.\PhysicalDrive`

func physicalDriveNumber(path string) (uint32, error) {
	number, found := strings.CutPrefix(path, physicalDrivePrefix)
	value, err := strconv.ParseUint(number, 10, 32)
	if !found || err != nil || strconv.FormatUint(value, 10) != number {
		return 0, errors.New("noncanonical physical drive path")
	}
	return uint32(value), nil
}

type diskExtent struct {
	disk          uint32
	start, length uint64
}

func verifyVolumeExtent(want, current diskExtent) error {
	if want.length == 0 || want != current {
		return errors.New("mounted volume no longer matches the verified disk extent")
	}
	return nil
}

type gptPartition struct {
	id, kind      vhdx.GUID
	start, length uint64
	attrs         uint64
	number        uint32
	service       bool
}

type gptLayout struct {
	id         vhdx.GUID
	partitions []gptPartition
}

var errNotGPT = errors.New("disk does not have a GPT layout")
var (
	basicDataType, _ = vhdx.ParseGUID("ebd0a0a2-b9e5-4433-87c0-68b6b72699c7")
	espType, _       = vhdx.ParseGUID("c12a7328-f81f-11d2-ba4b-00a0c93ec93b")
	msrType, _       = vhdx.ParseGUID("e3c9e316-0b5c-4db8-817d-f92df00215ae")
	cloudOSType, _   = vhdx.ParseGUID("0fc63daf-8483-4772-8e79-3d69d8477de4")
)

func parseGPTLayout(data []byte) (gptLayout, error) {
	const header, entry = 48, 144
	invalid := errors.New("invalid or ambiguous GPT layout")
	if len(data) < 8 {
		return gptLayout{}, invalid
	}
	uint32At := binary.LittleEndian.Uint32
	uint64At := binary.LittleEndian.Uint64
	if uint32At(data) != 1 {
		return gptLayout{}, errNotGPT
	}
	if len(data) < header {
		return gptLayout{}, invalid
	}
	count := uint32At(data[4:])
	first, usable := uint64At(data[24:]), uint64At(data[32:])
	last := first + usable
	layout := gptLayout{id: vhdx.GUID(data[8:24])}
	if layout.id.IsZero() || first == 0 || usable == 0 || last < first || last > 1<<63-1 ||
		count > 4096 || count > uint32At(data[40:]) || int(count) > (len(data)-header)/entry {
		return gptLayout{}, invalid
	}
	seenIDs := make(map[vhdx.GUID]bool)
	seenNumbers := make(map[uint32]bool)
	for index := 0; index < int(count); index++ {
		item := data[header+entry*index:][:entry]
		number := uint32At(item[24:])
		part := gptPartition{id: vhdx.GUID(item[48:64]), kind: vhdx.GUID(item[32:48]),
			start: uint64At(item[8:]), length: uint64At(item[16:]), attrs: uint64At(item[64:]), number: number, service: item[29] != 0}
		if uint32At(item) != 1 || part.id.IsZero() || part.kind.IsZero() || part.id == layout.id || seenIDs[part.id] || number == 0 || seenNumbers[number] ||
			part.start < first || part.start >= last || part.length == 0 || part.length > last-part.start {
			return gptLayout{}, invalid
		}
		seenIDs[part.id], seenNumbers[number] = true, true
		layout.partitions = append(layout.partitions, part)
	}
	slices.SortFunc(layout.partitions, func(left, right gptPartition) int {
		if left.start < right.start {
			return -1
		}
		if left.start > right.start {
			return 1
		}
		return 0
	})
	for index := 1; index < len(layout.partitions); index++ {
		previous := layout.partitions[index-1]
		if previous.start+previous.length > layout.partitions[index].start {
			return gptLayout{}, invalid
		}
	}
	return layout, nil
}

func (layout gptLayout) cachePartition(want string, number uint32) diskExtent {
	order := [...]vhdx.GUID{espType, msrType, cloudOSType, basicDataType}
	if len(layout.partitions) != len(order) {
		return diskExtent{}
	}
	for index, part := range layout.partitions {
		if part.kind != order[index] || part.number != uint32(index+1) {
			return diskExtent{}
		}
	}
	part := layout.partitions[3]
	if !part.basicData() || !strings.EqualFold(part.id.String(), want) {
		return diskExtent{}
	}
	return diskExtent{disk: number, start: part.start, length: part.length}
}

func (part gptPartition) basicData() bool {
	const disallowed = uint64(0x7f00000000000001)
	return part.kind == basicDataType && !part.service && part.attrs&disallowed == 0
}

func (layout gptLayout) onlyDataPartition(want string, number uint32) diskExtent {
	if len(layout.partitions) != 1 {
		return diskExtent{}
	}
	part := layout.partitions[0]
	if !part.basicData() || !strings.EqualFold(part.id.String(), want) {
		return diskExtent{}
	}
	return diskExtent{disk: number, start: part.start, length: part.length}
}

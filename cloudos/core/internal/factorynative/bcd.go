package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const managerID = "{9dea862c-5cdd-4e70-acc1-f32b344d4795}"

type bcdValue struct {
	kind uint32
	data []byte
}

type bcdHive struct {
	root              uint32
	cells             map[uint32][]byte
	stableWindowsKeys bool
}

func openHive(data []byte) (bcdHive, error) {
	const baseBlock = 4096
	result := bcdHive{cells: map[uint32][]byte{}}
	if len(data) < 2*baseBlock || len(data) > 16*mib || string(data[:4]) != "regf" || le.Uint32(data[4:]) != le.Uint32(data[8:]) ||
		le.Uint32(data[20:]) != 1 || le.Uint32(data[24:]) < 3 || le.Uint32(data[24:]) > 6 || le.Uint32(data[28:]) != 0 ||
		le.Uint32(data[32:]) != 1 || le.Uint32(data[44:]) != 1 {
		return result, errors.New("unsupported, dirty or malformed BCD hive base block; will not replay logs")
	}
	var checksum uint32
	for offset := 0; offset < 508; offset += 4 {
		checksum ^= le.Uint32(data[offset:])
	}
	switch checksum {
	case 0:
		checksum = 1
	case 0xffffffff:
		checksum = 0xfffffffe
	}
	if checksum != le.Uint32(data[508:]) || uint64(le.Uint32(data[40:])) != uint64(len(data)-baseBlock) {
		return result, errors.New("invalid BCD hive checksum or size")
	}
	result.root = le.Uint32(data[36:])
	for offset := baseBlock; offset < len(data); {
		remaining := data[offset:]
		if len(remaining) < baseBlock || string(remaining[:4]) != "hbin" || le.Uint32(remaining[4:]) != uint32(offset-baseBlock) {
			return result, errors.New("invalid BCD hive bin")
		}
		length := uint64(le.Uint32(remaining[8:]))
		if length < baseBlock || length%baseBlock != 0 || length > uint64(len(remaining)) {
			return result, errors.New("invalid BCD hive bin length")
		}
		end := offset + int(length)
		for cell := offset + 32; cell < end; {
			if end-cell < 8 {
				return result, errors.New("truncated BCD cell")
			}
			signed := int64(int32(le.Uint32(data[cell:])))
			length := max(signed, -signed)
			if length < 8 || length%8 != 0 || length > int64(end-cell) {
				return result, errors.New("invalid BCD hive cell length")
			}
			if signed < 0 {
				result.cells[uint32(cell-baseBlock)] = data[cell+4 : cell+int(length)]
			}
			cell += int(length)
		}
		offset = end
	}
	if _, err := result.key(result.root); err != nil {
		return result, err
	}
	return result, nil
}

func (hive bcdHive) key(offset uint32) ([]byte, error) {
	cell := hive.cells[offset]
	if len(cell) < 76 || string(cell[:2]) != "nk" || le.Uint16(cell[2:])&2 != 0 || (!hive.stableWindowsKeys && le.Uint32(cell[24:]) != 0) {
		return nil, fmt.Errorf("invalid BCD key at offset %#x", offset)
	}
	return cell, nil
}

func registryName(data []byte, compressed bool) (string, error) {
	if compressed {
		return string(data), nil
	}
	if len(data)%2 != 0 {
		return "", errors.New("invalid UTF-16 registry name length")
	}
	text := make([]uint16, len(data)/2)
	for index := range text {
		text[index] = le.Uint16(data[index*2:])
	}
	value := string(utf16.Decode(text))
	if strings.ContainsAny(value, "\x00\uFFFD") {
		return "", errors.New("invalid UTF-16 registry name")
	}
	return value, nil
}

func (hive bcdHive) subkeys(offset uint32, limit int, seen map[uint32]bool, depth int) ([]uint32, error) {
	cell := hive.cells[offset]
	if len(cell) < 4 || depth > 8 || seen[offset] {
		return nil, errors.New("invalid or cyclic BCD subkey list")
	}
	seen[offset] = true
	count := int(le.Uint16(cell[2:]))
	width := 4
	flavor := string(cell[:2])
	switch flavor {
	case "li", "ri":
	case "lf", "lh":
		width = 8
	default:
		return nil, errors.New("unsupported BCD subkey list")
	}
	if count < 1 || count > limit || 4+count*width > len(cell) {
		return nil, errors.New("BCD subkey list exceeds its bounds")
	}
	var result []uint32
	for index := range count {
		child := le.Uint32(cell[4+index*width:])
		if flavor == "ri" {
			list, err := hive.subkeys(child, limit-len(result), seen, depth+1)
			if err != nil {
				return nil, err
			}
			result = append(result, list...)
		} else {
			result = append(result, child)
		}
	}
	return result, nil
}

func (hive bcdHive) child(parent uint32, name string) (uint32, error) {
	children, err := hive.namedChildren(parent)
	if err != nil {
		return 0, err
	}
	for _, child := range children {
		if strings.EqualFold(child.name, name) {
			return child.offset, nil
		}
	}
	return 0, fs.ErrNotExist
}

type bcdChild struct {
	name   string
	offset uint32
}

func (hive bcdHive) namedChildren(parent uint32) ([]bcdChild, error) {
	key, err := hive.key(parent)
	if err != nil {
		return nil, err
	}
	count := le.Uint32(key[20:])
	if count == 0 {
		return nil, nil
	}
	if count > 4096 {
		return nil, errors.New("too many BCD subkeys")
	}
	children, err := hive.subkeys(le.Uint32(key[28:]), int(count), map[uint32]bool{}, 0)
	if err != nil || len(children) != int(count) {
		return nil, fmt.Errorf("BCD subkey count disagrees with index: %v", err)
	}
	result := make([]bcdChild, 0, len(children))
	seen := make(map[string]bool, len(children))
	for _, offset := range children {
		child, err := hive.key(offset)
		if err != nil {
			return nil, err
		}
		length := int(le.Uint16(child[72:]))
		if length == 0 || 76+length > len(child) || le.Uint32(child[16:]) != parent {
			return nil, errors.New("invalid BCD child key name or parent")
		}
		actual, err := registryName(child[76:76+length], le.Uint16(child[2:])&0x20 != 0)
		if err != nil {
			return nil, err
		}
		folded := strings.ToLower(actual)
		if seen[folded] {
			return nil, errors.New("duplicate BCD child key")
		}
		seen[folded] = true
		result = append(result, bcdChild{actual, offset})
	}
	return result, nil
}

func (hive bcdHive) readElement(object, field string) (bcdValue, error) {
	offset, err := hive.elementValueCell(object, field)
	if err != nil {
		return bcdValue{}, err
	}
	return hive.readValueCell(offset)
}

func (hive bcdHive) elementValueCell(object, field string) (uint32, error) {
	var err error
	key := hive.root
	for _, name := range []string{"Objects", object, "Elements", field} {
		key, err = hive.child(key, name)
		if err != nil {
			return 0, err
		}
	}
	return hive.singleValueCell(key, "Element")
}

func (hive bcdHive) singleValueCell(key uint32, expected string) (uint32, error) {
	cell, err := hive.key(key)
	if err != nil {
		return 0, err
	}
	list := hive.cells[le.Uint32(cell[40:])]
	if le.Uint32(cell[36:]) != 1 || len(list) < 4 {
		return 0, errors.New("invalid BCD value list")
	}
	offset := le.Uint32(list)
	value := hive.cells[offset]
	if len(value) < 20 || string(value[:2]) != "vk" {
		return 0, errors.New("invalid BCD value cell")
	}
	length := int(le.Uint16(value[2:]))
	if length == 0 || 20+length > len(value) {
		return 0, errors.New("invalid BCD value name")
	}
	name, err := registryName(value[20:20+length], le.Uint16(value[16:])&1 != 0)
	if err != nil || !strings.EqualFold(name, expected) {
		return 0, errors.New("unexpected BCD value name")
	}
	return offset, nil
}

func (hive bcdHive) readValueCell(offset uint32) (bcdValue, error) {
	value := hive.cells[offset]
	size := le.Uint32(value[4:])
	kind := le.Uint32(value[12:])
	if size&0x80000000 != 0 {
		size &^= 0x80000000
		if size > 4 {
			return bcdValue{}, errors.New("invalid inline BCD Element size")
		}
		return bcdValue{kind, value[8 : 8+size]}, nil
	}
	data := hive.cells[le.Uint32(value[8:])]
	if size > 4096 || size > uint32(len(data)) {
		return bcdValue{}, errors.New("BCD Element exceeds its data cell")
	}
	return bcdValue{kind, data[:size]}, nil
}

func checkBCD(registered profile, read func(string, string) (bcdValue, error)) error {
	return checkBCDWithDevice(registered, read, activeBCDDevice)
}

func checkBCDWithDevice(registered profile, read func(string, string) (bcdValue, error), deviceMatches func([]byte, profile, uint32) bool) error {
	text := func(object, field string, multi bool) (string, error) {
		kind := uint32(1)
		if multi {
			kind = 7
		}
		value, err := read(object, field)
		if err != nil || value.kind != kind || len(value.data)%2 != 0 {
			return "", fmt.Errorf("BCD %s/%s has no valid string value: %v", object, field, err)
		}
		name, rest, ok := takeEFIText(value.data)
		if multi {
			ok = ok && bytes.Equal(rest, []byte{0, 0})
		} else if len(rest) != 0 {
			ok = ok && object == managerID && field == "12000002" && bytes.Equal(rest, []byte{0, 0})
		}
		if !ok || name == "" || strings.ContainsRune(name, utf8.RuneError) {
			return "", fmt.Errorf("BCD %s/%s is not exactly one string", object, field)
		}
		return name, nil
	}
	loader, err := text(managerID, "23000003", false)
	loaderGUID, guidErr := vhdx.ParseGUID(loader)
	if err != nil || guidErr != nil || loaderGUID.IsZero() || !strings.EqualFold(loader, loaderGUID.Braced()) || strings.EqualFold(loader, managerID) {
		return fmt.Errorf("invalid BCD default Windows loader: %v", err)
	}
	if display, err := text(managerID, "24000001", true); err != nil || !strings.EqualFold(display, loader) {
		return fmt.Errorf("BCD display order is not the sole default loader: %v", err)
	}
	for _, field := range []string{"24000002", "24000007"} {
		if _, err := read(managerID, field); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("unexpected or unverifiable BCD boot override %s: %v", field, err)
		}
	}
	for _, record := range []struct{ object, field, want string }{
		{managerID, "12000002", windowsEFI}, {loader, "12000002", `\Windows\System32\winload.efi`}, {loader, "22000002", `\Windows`},
	} {
		if actual, err := text(record.object, record.field, false); err != nil || !strings.EqualFold(actual, record.want) {
			return fmt.Errorf("unexpected BCD %s path (expected %s): %v", record.field, record.want, err)
		}
	}
	manager, err := read(managerID, "11000001")
	if err != nil || manager.kind != 3 || !qualifiedBCD(manager.data, registered.disk, registered.esp) {
		return fmt.Errorf("BCD Boot Manager is not bound to the enrolled ESP: %v", err)
	}
	for _, field := range []struct {
		id     string
		locate uint32
	}{{"11000001", 0x12000002}, {"21000001", 0x22000002}} {
		value, err := read(loader, field.id)
		if err != nil || value.kind != 3 || !deviceMatches(value.data, registered, field.locate) {
			return fmt.Errorf("BCD %s is not bound to the expected active VHDX on enrolled P4: %v", field.id, err)
		}
	}
	return nil
}

func qualifiedBCD(data []byte, disk, partition vhdx.GUID) bool {
	return len(data) == 88 && le.Uint32(data[16:]) == 6 && le.Uint32(data[24:]) == 72 &&
		vhdx.GUID(data[32:48]) == partition && vhdx.GUID(data[56:72]) == disk
}

func activeBCDDevice(data []byte, registered profile, locate uint32) bool {
	embedded, ok := bcdDeviceRoot(data, registered, locate)
	if !ok {
		return false
	}
	path, extra, valid := takeEFIText(data[embedded+88:])
	return valid && len(extra) == 0 && strings.EqualFold(path, cachelayout.FactoryActive)
}

func bcdDeviceRoot(data []byte, registered profile, locate uint32) (int, bool) {
	if len(data) < 178 || len(data)%2 != 0 || le.Uint32(data[24:]) != uint32(len(data)-16) || !allBytes(data[:16], 0) {
		return 0, false
	}
	var embedded int
	switch le.Uint32(data[16:]) {
	case 6:
		if le.Uint32(data[48:]) != 6 || int(le.Uint32(data[80:])) != len(data)-72 || allBytes(data[32:48], 0) || allBytes(data[56:72], 0) {
			return 0, false
		}
		embedded = 88
	case 8:
		const locateOffset = 30
		const locateStart = 16 + locateOffset
		const vhdStart = locateStart + 40
		if le.Uint32(data[36:]) != locate || le.Uint32(data[40:]) != locateOffset || le.Uint32(data[locateStart+8:]) != uint32(len(data)-locateStart) ||
			le.Uint32(data[locateStart+16:]) != 6 || le.Uint32(data[vhdStart+8:]) != uint32(len(data)-vhdStart) {
			return 0, false
		}
		embedded = vhdStart + 16
	default:
		return 0, false
	}
	root := data[embedded:]
	if len(root) < 90 || le.Uint32(root) != 5 || le.Uint32(root[4:]) != 1 || int(le.Uint32(root[8:])) != len(root)-4 || le.Uint32(root[12:]) != 5 ||
		!qualifiedBCD(root[:88], registered.disk, registered.cache) {
		return 0, false
	}
	return embedded, true
}

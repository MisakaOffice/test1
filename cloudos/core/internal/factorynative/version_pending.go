package factorynative

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

func checkVersionPendingHives(read func(string, int) (bcdHive, error)) error {
	system, err := read("SYSTEM", 32*mib)
	if err != nil {
		return err
	}
	if err := checkVersionSystemHive(system); err != nil {
		return err
	}
	software, err := read("SOFTWARE", 128*mib)
	if err != nil {
		return err
	}
	for _, segments := range [][]string{
		{"Microsoft", "Windows", "CurrentVersion", "Component Based Servicing", "RebootPending"},
		{"Microsoft", "Windows", "CurrentVersion", "Component Based Servicing", "RebootInProgress"},
		{"Microsoft", "Windows", "CurrentVersion", "Component Based Servicing", "PackagesPending"},
		{"Microsoft", "Windows", "CurrentVersion", "WindowsUpdate", "Auto Update", "RebootRequired"},
	} {
		_, err := versionHiveKey(software, software.root, segments...)
		if err == nil {
			return fmt.Errorf("Windows registry indicates unfinished servicing (%s); resume the draft", segments[len(segments)-1])
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	key, err := versionHiveKey(software, software.root, "Microsoft", "Updates")
	if err == nil {
		value, err := versionHiveValue(software, key, "UpdateExeVolatile")
		if !errors.Is(err, fs.ErrNotExist) && (err != nil || value.kind != 4 || len(value.data) != 4 || le.Uint32(value.data) != 0) {
			return fmt.Errorf("Windows UpdateExeVolatile is pending or unverifiable: %v", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func checkVersionSystemHive(hive bcdHive) error {
	selectKey, err := versionHiveKey(hive, hive.root, "Select")
	if err != nil {
		return fmt.Errorf("cannot identify Windows control sets: %w", err)
	}
	seen := map[uint32]bool{}
	for _, name := range []string{"Current", "Default"} {
		value, err := versionHiveValue(hive, selectKey, name)
		if err != nil || value.kind != 4 || len(value.data) != 4 {
			return fmt.Errorf("Windows Select/%s is missing or invalid: %v", name, err)
		}
		number := le.Uint32(value.data)
		if number < 1 || number > 999 {
			return errors.New("Windows control set number is outside the supported range")
		}
		if seen[number] {
			continue
		}
		seen[number] = true
		key, err := versionHiveKey(hive, hive.root, fmt.Sprintf("ControlSet%03d", number), "Control", "Session Manager")
		if err != nil {
			return fmt.Errorf("cannot inspect Windows Session Manager: %w", err)
		}
		for _, pending := range []string{"PendingFileRenameOperations", "PendingFileRenameOperations2"} {
			value, err := versionHiveValue(hive, key, pending)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil || value.kind != 7 || (len(value.data) != 2 && len(value.data) != 4) || !allBytes(value.data, 0) {
				return fmt.Errorf("Windows %s is present or unverifiable; resume the draft: %v", pending, err)
			}
		}
	}
	return nil
}

func versionHiveKey(hive bcdHive, key uint32, names ...string) (uint32, error) {
	var err error
	for _, name := range names {
		key, err = hive.child(key, name)
		if err != nil {
			return 0, err
		}
	}
	return key, nil
}

func versionHiveValue(hive bcdHive, key uint32, name string) (bcdValue, error) {
	cell, err := hive.key(key)
	if err != nil {
		return bcdValue{}, err
	}
	count := le.Uint32(cell[36:])
	if count == 0 {
		return bcdValue{}, fs.ErrNotExist
	}
	list := hive.cells[le.Uint32(cell[40:])]
	if count > 4096 || uint64(count)*4 > uint64(len(list)) {
		return bcdValue{}, errors.New("invalid registry value list")
	}
	var result *bcdValue
	for index := range count {
		value := hive.cells[le.Uint32(list[4*index:])]
		if len(value) < 20 || string(value[:2]) != "vk" {
			return bcdValue{}, errors.New("invalid registry value cell")
		}
		length := int(le.Uint16(value[2:]))
		if length > len(value)-20 {
			return bcdValue{}, errors.New("invalid registry value name length")
		}
		actual, err := registryName(value[20:20+length], le.Uint16(value[16:])&1 != 0)
		if err != nil {
			return bcdValue{}, err
		}
		if !strings.EqualFold(actual, name) {
			continue
		}
		if result != nil {
			return bcdValue{}, errors.New("ambiguous Windows registry value")
		}
		size := le.Uint32(value[4:])
		kind := le.Uint32(value[12:])
		data := hive.cells[le.Uint32(value[8:])]
		if size&0x80000000 != 0 {
			size &^= 0x80000000
			data = value[8:12]
		}
		if size > 4096 || uint64(size) > uint64(len(data)) {
			return bcdValue{}, errors.New("unsupported or invalid registry value data length")
		}
		result = &bcdValue{kind, data[:size]}
	}
	if result == nil {
		return bcdValue{}, fs.ErrNotExist
	}
	return *result, nil
}

func openVersionWindowsHive(data []byte) (bcdHive, error) {
	const block = 4096
	const maxCells = 2 << 20
	invalid := errors.New("unsupported, malformed or unclean Windows registry hive (log replay prohibited)")
	if len(data) < 2*block || len(data) > 128*mib || string(data[:4]) != "regf" ||
		le.Uint32(data[20:]) != 1 || le.Uint32(data[24:]) < 3 || le.Uint32(data[24:]) > 6 || le.Uint32(data[28:]) != 0 ||
		le.Uint32(data[32:]) != 1 || le.Uint32(data[44:]) != 1 {
		return bcdHive{}, invalid
	}
	if le.Uint32(data[4:]) != le.Uint32(data[8:]) {
		return bcdHive{}, errors.New("registry hive needs Windows transaction log replay; resume the draft before publishing")
	}
	bins := le.Uint32(data[40:])
	if bins < block || bins%block != 0 || uint64(bins) > uint64(len(data)-block) {
		return bcdHive{}, errors.New("invalid Windows registry hive storage length")
	}
	data = data[:block+int(bins)]
	var checksum uint32
	for offset := 0; offset < 508; offset += 4 {
		checksum ^= le.Uint32(data[offset:])
	}
	if checksum == 0 {
		checksum = 1
	} else if checksum == 0xffffffff {
		checksum = 0xfffffffe
	}
	if checksum != le.Uint32(data[508:]) {
		return bcdHive{}, invalid
	}
	result := bcdHive{root: le.Uint32(data[36:]), cells: map[uint32][]byte{}, stableWindowsKeys: true}
	for offset := block; offset < len(data); {
		remaining := data[offset:]
		if len(remaining) < block || string(remaining[:4]) != "hbin" || le.Uint32(remaining[4:]) != uint32(offset-block) {
			return bcdHive{}, invalid
		}
		length := int(le.Uint32(remaining[8:]))
		if length < block || length%block != 0 || length > len(remaining) {
			return bcdHive{}, invalid
		}
		end := offset + length
		for cell := offset + 32; cell < end; {
			if end-cell < 8 {
				return bcdHive{}, invalid
			}
			signed := int64(int32(le.Uint32(data[cell:])))
			length := max(signed, -signed)
			if length < 8 || length%8 != 0 || length > int64(end-cell) || len(result.cells) >= maxCells {
				return bcdHive{}, invalid
			}
			if signed < 0 {
				result.cells[uint32(cell-block)] = data[cell+4 : cell+int(length)]
			}
			cell += int(length)
		}
		offset = end
	}
	if _, err := result.key(result.root); err != nil {
		return bcdHive{}, err
	}
	return result, nil
}

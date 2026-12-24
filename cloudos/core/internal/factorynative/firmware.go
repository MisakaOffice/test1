package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	efiDirectory     = "/sys/firmware/efi/efivars"
	globalEFI        = "-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	windowsEFI       = `\EFI\Microsoft\Boot\bootmgfw.efi`
	repairIntentName = "CloudOSBootIntent"
	repairIntentGUID = "7c1f5a2e-3d8b-4e61-9f0a-5b2c8d4e1a37"
)

type efiStore interface {
	read(string) ([]byte, error)
	names() ([]string, error)
	createNext(uint16) error
	createVendor(name, guid string, data []byte) error
	deleteVendor(name, guid string) error
}

type bootTimeoutStore interface {
	bootMenuTimeout() (uint16, error)
	setBootMenuTimeout(uint16) error
}

type bootEntry struct {
	name string
	num  uint16
	data []byte
}

type bootState struct {
	current, order []byte
	windows, cloud bootEntry
	next           *uint16
}

func encodeEFI(text string) []byte {
	var data []byte
	for _, unit := range utf16.Encode([]rune(text)) {
		data = le.AppendUint16(data, unit)
	}
	return data
}

func takeEFIText(data []byte) (string, []byte, bool) {
	var units []uint16
	for len(data) >= 2 {
		unit := le.Uint16(data)
		data = data[2:]
		if unit == 0 {
			text := string(utf16.Decode(units))
			return text, data, !strings.ContainsRune(text, utf8.RuneError)
		}
		units = append(units, unit)
	}
	return "", nil, false
}

func efiLoader(data []byte, esp partition) string {
	if len(data) < 8 || le.Uint32(data)&1 == 0 || le.Uint32(data)&^uint32(0x0b) != 0 {
		return ""
	}
	pathSize := int(le.Uint16(data[4:]))
	_, path, ok := takeEFIText(data[6:])
	if !ok || pathSize < 50 || pathSize > len(path) {
		return ""
	}
	path = path[:pathSize]
	var foundHD bool
	var loader string
	for len(path) >= 4 {
		size := int(le.Uint16(path[2:]))
		if size < 4 || size > len(path) {
			return ""
		}
		node := path[:size]
		switch [2]byte{node[0], node[1]} {
		case [2]byte{4, 1}:
			if foundHD || size != 42 || le.Uint32(node[4:]) != esp.number || le.Uint64(node[8:]) != esp.first ||
				le.Uint64(node[16:]) != esp.count || !bytes.Equal(node[24:40], esp.id[:]) || node[40] != 2 || node[41] != 2 {
				return ""
			}
			foundHD = true
		case [2]byte{4, 4}:
			name, extra, valid := takeEFIText(node[4:])
			if !foundHD || loader != "" || !valid || len(extra) != 0 || name == "" {
				return ""
			}
			loader = name
		case [2]byte{0x7f, 0xff}:
			if foundHD && size == 4 && len(path) == 4 {
				return loader
			}
			return ""
		default:
			if foundHD || (node[0] != 1 && node[0] != 2 && node[0] != 3) {
				return ""
			}
		}
		path = path[size:]
	}
	return ""
}

func matchesWindowsOption(data []byte, esp partition) bool {
	return strings.EqualFold(efiLoader(data, esp), windowsEFI)
}

func bootNumber(name string) (uint16, bool) {
	if len(name) != 8 || !strings.HasPrefix(name, "Boot") {
		return 0, false
	}
	parsed, err := strconv.ParseUint(name[4:], 16, 16)
	return uint16(parsed), err == nil
}

func inspectFirmware(store efiStore, esp partition) (bootState, error) {
	return inspectFirmwareMode(store, esp, true)
}

func inspectFirmwareMode(store efiStore, esp partition, requireWindows bool) (bootState, error) {
	return inspectFirmwareEntries(store, esp, requireWindows, nil)
}

func inspectFirmwareEntries(store efiStore, esp partition, requireWindows bool, visit func(bootEntry) error) (bootState, error) {
	var state bootState
	var err error
	state.current, err = store.read("BootCurrent")
	if err != nil || len(state.current) != 2 {
		return state, fmt.Errorf("cannot verify UEFI BootCurrent: %v", err)
	}
	state.order, err = store.read("BootOrder")
	if err != nil || len(state.order) < 2 || len(state.order)%2 != 0 {
		return state, fmt.Errorf("cannot verify UEFI BootOrder: %v", err)
	}
	order := map[uint16]bool{}
	for offset := 0; offset < len(state.order); offset += 2 {
		number := le.Uint16(state.order[offset:])
		if order[number] {
			return state, errors.New("duplicate entries in UEFI BootOrder")
		}
		order[number] = true
	}
	if next, err := store.read("BootNext"); err == nil && len(next) == 2 {
		state.next = new(le.Uint16(next))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return state, fmt.Errorf("malformed or unreadable existing BootNext: %v", err)
	}
	names, err := store.names()
	if err != nil {
		return state, err
	}
	seen := map[uint16]bool{}
	for _, name := range names {
		number, ok := bootNumber(name)
		if !ok {
			continue
		}
		if seen[number] {
			return state, fmt.Errorf("duplicate variable for Boot%04X", number)
		}
		seen[number] = true
		data, err := store.read(name)
		if err != nil {
			return state, fmt.Errorf("read UEFI %s: %w", name, err)
		}
		entry := bootEntry{name, number, data}
		if visit != nil {
			if err := visit(entry); err != nil {
				return state, err
			}
		}
		if matchesWindowsOption(data, esp) {
			if state.windows.name != "" {
				return state, errors.New("multiple active Windows EFI entries for the registered ESP")
			}
			state.windows = entry
		}
		if number == le.Uint16(state.order) {
			switch strings.ToLower(efiLoader(data, esp)) {
			case `\efi\cloudos\shimx64.efi`, `\efi\cloudos\grubx64.efi`, `\efi\debian\shimx64.efi`, `\efi\debian\grubx64.efi`:
				state.cloud = entry
			}
		}
	}
	if requireWindows && state.windows.name == "" || state.windows.name != "" && state.windows.num == le.Uint16(state.current) {
		return state, errors.New("no unique active Windows Boot Manager for the registered ESP, distinct from BootCurrent")
	}
	return state, nil
}

func scheduleFirmware(store efiStore, esp partition, expected bootState) error {
	before, err := inspectFirmware(store, esp)
	if err != nil {
		return err
	}
	if expected.next != nil || before.next != nil || !sameBoot(before, expected) || before.cloud.name == "" {
		return errors.New("BootNext already exists, firmware changed, or CloudOS is not first in BootOrder")
	}
	if err := store.createNext(before.windows.num); err != nil {
		return fmt.Errorf("cannot confirm exclusive BootNext write; do not reboot: %w", err)
	}
	after, err := inspectFirmware(store, esp)
	if err != nil || after.next == nil || *after.next != before.windows.num || !sameBoot(after, before) {
		return fmt.Errorf("BootNext/BootOrder/entry readback did not match; do not reboot: %v", err)
	}
	return nil
}

func normalizeFirmwareTimeout(store efiStore) (bool, error) {
	access, ok := store.(bootTimeoutStore)
	if !ok {
		return false, nil
	}
	current, err := access.bootMenuTimeout()
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current == 0 {
		return false, nil
	}
	if err := access.setBootMenuTimeout(0); err != nil {
		return false, err
	}
	after, err := access.bootMenuTimeout()
	if err != nil {
		return false, err
	}
	if after != 0 {
		return false, fmt.Errorf("UEFI Timeout readback remained %d", after)
	}
	return true, nil
}

func sameBoot(left, right bootState) bool {
	return slices.Equal(left.current, right.current) && slices.Equal(left.order, right.order) && left.windows.name == right.windows.name &&
		bytes.Equal(left.windows.data, right.windows.data) && left.cloud.name == right.cloud.name && bytes.Equal(left.cloud.data, right.cloud.data)
}

func clearRepairIntent(store efiStore) error {
	if err := store.deleteVendor(repairIntentName, repairIntentGUID); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("repair intent could not be removed: %w", err)
	}
	return nil
}

func writeRepairIntent(store efiStore, systemID string) error {
	if err := clearRepairIntent(store); err != nil {
		return fmt.Errorf("clear stale repair intent: %w", err)
	}
	if err := store.createVendor(repairIntentName, repairIntentGUID, []byte("repair:"+systemID+"\n")); err != nil {
		return fmt.Errorf("write repair intent: %w", err)
	}
	return nil
}

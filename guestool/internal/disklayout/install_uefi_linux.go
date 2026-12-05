package disklayout

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const installEFIDir = "/sys/firmware/efi/efivars"
const installEFIGlobal = "-8be4df61-93ca-11d2-aa0d-00e098032b8c"

func inspectInstallFirmware() (installFirmware, error) {
	var state installFirmware
	var stats syscall.Statfs_t
	if err := syscall.Statfs(installEFIDir, &stats); err != nil || stats.Type != 0xde5e81e4 || stats.Flags&1 != 0 {
		return state, errors.New("UEFI registration requires a mounted, writable efivarfs")
	}
	size, err := os.ReadFile("/sys/firmware/efi/fw_platform_size")
	if err != nil || strings.TrimSpace(string(size)) != "64" {
		return state, errors.New("CloudOS requires 64-bit UEFI firmware")
	}
	read := func(name string) ([]byte, error) {
		return os.ReadFile(filepath.Join(installEFIDir, name+installEFIGlobal))
	}
	if _, err := read("BootNext"); !errors.Is(err, os.ErrNotExist) {
		return state, errors.New("existing or unreadable UEFI BootNext; refusing default boot registration")
	}
	current, err := read("BootCurrent")
	if err != nil || len(current) != 6 {
		return state, errors.New("cannot verify UEFI BootCurrent")
	}
	state.current = binary.LittleEndian.Uint16(current[4:])
	order, err := read("BootOrder")
	if err != nil || len(order) < 6 || len(order)%2 != 0 || binary.LittleEndian.Uint32(order) != 7 {
		return state, errors.New("cannot verify writable UEFI BootOrder format")
	}
	seen := map[uint16]bool{}
	for offset := 4; offset < len(order); offset += 2 {
		slot := binary.LittleEndian.Uint16(order[offset:])
		if seen[slot] {
			return state, errors.New("duplicate UEFI BootOrder option")
		}
		seen[slot] = true
		state.order = append(state.order, slot)
	}
	entries, err := os.ReadDir(installEFIDir)
	if err != nil {
		return state, err
	}
	state.entries = make(map[uint16][]byte)
	for _, entry := range entries {
		name, global := strings.CutSuffix(entry.Name(), installEFIGlobal)
		if !global || len(name) != 8 || !strings.HasPrefix(name, "Boot") || !installBootNumber.MatchString(strings.ToUpper(name[4:])) {
			continue
		}
		number, _ := strconv.ParseUint(name[4:], 16, 16)
		if _, duplicate := state.entries[uint16(number)]; duplicate {
			return state, errors.New("duplicate UEFI boot option variable")
		}
		data, err := read(name)
		if err != nil || len(data) < 10 {
			return state, fmt.Errorf("cannot read UEFI option %s", name)
		}
		state.entries[uint16(number)] = data
	}
	return state, nil
}

func writeInstallEFI(name string, data []byte, fresh bool) error {
	flags := os.O_WRONLY | syscall.O_NOFOLLOW
	if fresh {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := os.OpenFile(filepath.Join(installEFIDir, name+installEFIGlobal), flags, 0600)
	if err != nil {
		return err
	}
	count, err := file.Write(data)
	if err == nil && count != len(data) {
		err = io.ErrShortWrite
	}
	return errors.Join(err, file.Close())
}

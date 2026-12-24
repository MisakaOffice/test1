package disklayout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"unicode/utf16"
)

type installFirmware struct {
	current uint16
	order   []uint16
	entries map[uint16][]byte
}

func (state installFirmware) fingerprint() string {
	data, _ := json.Marshal([]any{state.current, state.order, state.entries})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (state installFirmware) freeSlot() (uint16, error) {
	for index := range 1 << 16 {
		slot := uint16(index)
		if _, exists := state.entries[slot]; !exists && slot != state.current && !slices.Contains(state.order, slot) {
			return slot, nil
		}
	}
	return 0, errors.New("no unused UEFI boot option")
}

func installEFIText(text string) []byte {
	var data []byte
	for _, unit := range utf16.Encode([]rune(text + "\x00")) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return data
}

func cloudInstallBootOption(plan Plan, sector uint64, espGUID string) []byte {
	le := binary.LittleEndian
	esp := plan.Partitions[0]
	path := make([]byte, 42)
	copy(path, []byte{4, 1, 42, 0})
	le.PutUint32(path[4:], 1)
	le.PutUint64(path[8:], esp.OffsetBytes/sector)
	le.PutUint64(path[16:], esp.SizeBytes/sector)
	putGPTGUID(path[24:40], espGUID)
	path[40], path[41] = 2, 2
	loader := installEFIText(BootLoaderPath)
	path = le.AppendUint16(append(path, 4, 4), uint16(4+len(loader)))
	path = append(path, loader...)
	path = append(path, 0x7f, 0xff, 4, 0)
	data := le.AppendUint32(nil, 7)
	data = le.AppendUint32(data, 1)
	data = le.AppendUint16(data, uint16(len(path)))
	return append(append(data, installEFIText("CloudOS")...), path...)
}

func registerInstallFirmware(ctx context.Context, fingerprint string, slot uint16, option []byte, read func() (installFirmware, error), write func(string, []byte, bool) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	before, err := read()
	if err != nil || before.fingerprint() != fingerprint {
		return errors.Join(errors.New("UEFI boot state changed after confirmation"), err)
	}
	if available, err := before.freeSlot(); err != nil || available != slot {
		return errors.New("confirmed UEFI boot slot is no longer available")
	}
	if err := write(fmt.Sprintf("Boot%04X", slot), option, true); err != nil {
		return fmt.Errorf("create CloudOS UEFI option: %w", err)
	}
	before.entries = maps.Clone(before.entries)
	before.entries[slot] = option
	after, err := read()
	if err != nil || after.fingerprint() != before.fingerprint() || !bytes.Equal(after.entries[slot], option) {
		return errors.Join(errors.New("CloudOS UEFI option or existing boot state failed readback; BootOrder was not changed by the installer"), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	order := binary.LittleEndian.AppendUint32(nil, 7)
	before.order = append([]uint16{slot}, before.order...)
	for _, number := range before.order {
		order = binary.LittleEndian.AppendUint16(order, number)
	}
	if err := write("BootOrder", order, false); err != nil {
		return fmt.Errorf("set CloudOS first in UEFI BootOrder: %w", err)
	}
	after, err = read()
	if err != nil || after.fingerprint() != before.fingerprint() {
		return errors.Join(errors.New("UEFI BootOrder or boot entries failed final readback"), err)
	}
	return nil
}

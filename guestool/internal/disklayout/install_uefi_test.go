package disklayout

import (
	"bytes"
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"testing"
)

func TestInstallerUEFIUpdatesOnlyFreshOptionAndBootOrder(t *testing.T) {
	plan, err := PreviewWithSectorSize(128_000_000_000, 12, 4096)
	if err != nil {
		t.Fatal(err)
	}
	before := installFirmware{current: 8, order: []uint16{8, 2}, entries: map[uint16][]byte{8: {8}, 2: {2}, 0: {4}}}
	option := cloudInstallBootOption(plan, 4096, fixtureIdentity.ESPPARTUUID)
	label := installEFIText("CloudOS")
	loader := installEFIText(BootLoaderPath)
	node := option[10+len(label):]
	if len(node) < 42 || binary.LittleEndian.Uint32(node[4:]) != 1 || binary.LittleEndian.Uint64(node[8:]) != plan.Partitions[0].OffsetBytes/4096 ||
		binary.LittleEndian.Uint64(node[16:]) != plan.Partitions[0].SizeBytes/4096 || !bytes.Contains(node[42:], loader) {
		t.Fatalf("option does not target the exact new ESP and shim: %x", option)
	}
	current := before
	current.entries = maps.Clone(before.entries)
	var writes []string
	read := func() (installFirmware, error) { return current, nil }
	write := func(name string, data []byte, fresh bool) error {
		writes = append(writes, name)
		switch name {
		case "Boot0001":
			if !fresh || !bytes.Equal(data, option) {
				t.Fatal("incorrect fresh EFI entry")
			}
			current.entries[1] = data
		case "BootOrder":
			if fresh || !bytes.Equal(data, []byte{7, 0, 0, 0, 1, 0, 8, 0, 2, 0}) {
				t.Fatal("incorrect EFI order")
			}
			current.order = []uint16{1, 8, 2}
		}
		return nil
	}
	if err := registerInstallFirmware(t.Context(), before.fingerprint(), 1, option, read, write); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(writes, []string{"Boot0001", "BootOrder"}) {
		t.Fatalf("unexpected firmware writes: %v", writes)
	}
}

func TestInstallerUEFIRefusesDriftAndStopsBeforeBootOrderOnBadReadback(t *testing.T) {
	before := installFirmware{current: 8, order: []uint16{8}, entries: map[uint16][]byte{8: {8}, 0: {4}}}
	for _, changed := range []bool{true, false} {
		current := before
		current.entries = maps.Clone(before.entries)
		if changed {
			current.order = []uint16{8, 2}
		}
		var writes []string
		err := registerInstallFirmware(t.Context(), before.fingerprint(), 1, []byte{1}, func() (installFirmware, error) {
			return current, nil
		}, func(name string, _ []byte, _ bool) error {
			writes = append(writes, name)
			if name != "Boot0001" {
				return errors.New("unexpected firmware write")
			}
			current.entries[1] = []byte{2}
			return nil
		})
		if err == nil || changed && len(writes) != 0 || !changed && !slices.Equal(writes, []string{"Boot0001"}) {
			t.Fatalf("changed=%t writes=%v err=%v", changed, writes, err)
		}
	}
}

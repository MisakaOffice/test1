package factorynative

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
)

type instanceEFIStoreFixture struct {
	*efiFixture
	create func(uint16, []byte) error
	list   func([]string) []string
}

func (store *instanceEFIStoreFixture) createBootEntry(number uint16, option []byte) error {
	return store.create(number, option)
}

func (store *instanceEFIStoreFixture) names() ([]string, error) {
	names, err := store.efiFixture.names()
	if store.list != nil {
		names = store.list(names)
	}
	return names, err
}

func instanceEFIFixture(t *testing.T) (*instanceEFIStoreFixture, identity, InstanceBCDTarget, string) {
	t.Helper()
	registered, disk, _ := testSeal(t)
	esp := disk.table.parts[0]
	target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	loader := `\EFI\CloudOS\Instances\` + target.PoolID + `\` + target.InstanceID + `\bootmgfw.efi`
	store := &instanceEFIStoreFixture{efiFixture: &efiFixture{vars: map[string][]byte{
		"BootCurrent": {1, 0}, "BootOrder": {1, 0, 0, 0, 2, 0}, "Boot0001": bootFixture(esp, `\EFI\CloudOS\shimx64.efi`), "Boot0002": bootFixture(esp, windowsEFI),
	}}}
	boot, err := inspectFirmware(store, esp)
	if err != nil {
		t.Fatal(err)
	}
	return store, identity{disk: disk, firmware: boot, windowsBoot: boot.windows.num}, target, loader
}

func TestInstanceEFIRegisterAndRetry(t *testing.T) {
	store, state, target, loader := instanceEFIFixture(t)
	esp := state.disk.table.parts[0]
	store.vars["Boot0003"] = bootFixture(esp, strings.Replace(loader, target.InstanceID, target.PoolID, 1))
	if _, err := inspectInstanceBootEntry(store, esp, target); !errors.Is(err, errInstanceBootEntryMissing) {
		t.Fatalf("missing: %v", err)
	}
	if err := preflightInstanceEFIStore(store, state, target); err != nil || store.writes != 0 {
		t.Fatalf("preflight: %v writes=%d", err, store.writes)
	}
	store.create = func(number uint16, option []byte) error {
		if number != 4 || store.vars["Boot0004"] != nil {
			t.Fatalf("not an exclusive free slot: %d", number)
		}
		store.writes++
		store.vars["Boot0004"] = bytes.Clone(option)
		store.list = func(names []string) []string { store.list = nil; return []string{"Boot0001", "Boot0002", "Boot0003"} }
		return nil
	}
	for range 2 {
		entry, err := registerInstanceEFIStore(t.Context(), store, state, target)
		if err != nil || entry.name != "Boot0004" || efiLoader(entry.data, esp) != loader || store.writes != 1 {
			t.Fatalf("registration: %s %v writes=%d", entry.name, err, store.writes)
		}
	}
}

func TestInstanceEFIFailsClosedBeforeESPOrRegistration(t *testing.T) {
	for _, fault := range []string{"inactive", "bad-attributes", "malformed-size", "long-path", "wrong-hd", "optional-data", "in-order", "duplicate", "wrong-current", "order-drift", "windows-drift", "cloud-drift", "next", "expected-next", "wrong-disk", "wrong-cache", "no-slot"} {
		t.Run(fault, func(t *testing.T) {
			store, state, target, loader := instanceEFIFixture(t)
			esp := state.disk.table.parts[0]
			option := bootFixture(esp, strings.ToUpper(loader))
			store.vars["Boot0005"] = option
			switch fault {
			case "inactive":
				option[0] = 0
			case "bad-attributes":
				option[0] = 0xff
			case "malformed-size":
				option[4]--
			case "long-path":
				_, path, _ := takeEFIText(option[6:])
				start := len(option) - len(path)
				le.PutUint16(option[4:], uint16(len(path)+4))
				store.vars["Boot0005"] = append(append(option[:start:start], 1, 1, 4, 0), path...)
			case "wrong-hd":
				esp.first++
				store.vars["Boot0005"] = bootFixture(esp, loader)
			case "optional-data":
				store.vars["Boot0005"] = append(option, 0)
			case "in-order":
				store.vars["BootOrder"] = append(store.vars["BootOrder"], 5, 0)
			case "duplicate":
				store.vars["Boot0006"] = option
			case "wrong-current":
				store.vars["BootCurrent"] = []byte{9, 0}
			case "order-drift":
				store.vars["BootOrder"] = []byte{1, 0}
			case "windows-drift":
				store.vars["Boot0002"][6]++
			case "cloud-drift":
				store.vars["Boot0001"][6]++
			case "next":
				store.vars["BootNext"] = []byte{5, 0}
			case "expected-next":
				state.firmware.next = new(uint16)
			case "wrong-disk":
				target.DiskGUID = fixtureGUID(t, "bc000101-abcd-1234-9876-000000000002")
			case "wrong-cache":
				target.CachePartUUID = target.DiskGUID
			case "no-slot":
				delete(store.vars, "Boot0005")
				order := []byte{1, 0, 0, 0}
				for slot := 2; slot < 1<<16; slot++ {
					order = le.AppendUint16(order, uint16(slot))
				}
				store.vars["BootOrder"] = order
				state.firmware.order = bytes.Clone(order)
			}
			if err := preflightInstanceEFIStore(store, state, target); err == nil || errors.Is(err, errInstanceBootEntryMissing) {
				t.Fatalf("preflight: %v", err)
			}
			if _, err := registerInstanceEFIStore(t.Context(), store, state, target); err == nil || errors.Is(err, errInstanceBootEntryMissing) || store.writes != 0 {
				t.Fatalf("registration: %v writes=%d", err, store.writes)
			}
			if fault != "wrong-disk" && fault != "wrong-cache" && fault != "expected-next" && !strings.HasSuffix(fault, "-drift") {
				if _, err := inspectInstanceBootEntry(store, state.disk.table.parts[0], target); err == nil || errors.Is(err, errInstanceBootEntryMissing) {
					t.Fatalf("inspection: %v", err)
				}
			}
		})
	}
}

func TestInstanceEFIWriteFailuresAndReadback(t *testing.T) {
	for _, fault := range []string{"cancel", "collision", "uncertain-write", "changed-bytes", "duplicate", "new-next", "order-drift", "lost"} {
		t.Run(fault, func(t *testing.T) {
			store, state, target, _ := instanceEFIFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if fault == "cancel" {
				cancel()
			}
			store.create = func(number uint16, data []byte) error {
				if number != 3 || store.writes != 0 {
					t.Fatal("unexpected extra write")
				}
				store.writes++
				if fault == "collision" {
					return fs.ErrExist
				}
				store.vars["Boot0003"] = bytes.Clone(data)
				switch fault {
				case "uncertain-write":
					return fs.ErrInvalid
				case "changed-bytes":
					store.vars["Boot0003"][6]++
				case "duplicate":
					store.vars["Boot0004"] = data
				case "new-next":
					store.vars["BootNext"] = []byte{3, 0}
				case "order-drift":
					store.vars["BootOrder"] = []byte{1, 0}
				case "lost":
					delete(store.vars, "Boot0003")
				}
				return nil
			}
			if _, err := registerInstanceEFIStore(ctx, store, state, target); err == nil || errors.Is(err, errInstanceBootEntryMissing) {
				t.Fatalf("unexpected result: %v", err)
			}
			if fault == "uncertain-write" {
				if _, err := registerInstanceEFIStore(ctx, store, state, target); err != nil {
					t.Fatalf("retry: %v", err)
				}
			}
			if fault == "cancel" && store.writes != 0 {
				t.Fatal("cancelled write")
			}
		})
	}
}

func TestInstanceEFIFilePathIdentity(t *testing.T) {
	for _, variant := range []string{"backup", "description-only", "truncated-path-list", "split", "dot-segment", "lowercase-variable"} {
		t.Run(variant, func(t *testing.T) {
			store, state, target, loader := instanceEFIFixture(t)
			esp := state.disk.table.parts[0]
			option := bootFixture(esp, loader)
			_, device, _ := takeEFIText(option[6:])
			switch variant {
			case "backup":
				option = bootFixture(esp, loader+".bak")
			case "description-only":
				option = bootFixture(esp, `\EFI\Other\other.efi`)
				_, device, _ = takeEFIText(option[6:])
				option = append(append(option[:6:6], encodeEFI(loader+"\x00")...), device...)
			case "truncated-path-list":
				option = append(option[:6:6], encodeEFI(loader+"\x00")...)
			case "split":
				directory := strings.TrimSuffix(loader, `\bootmgfw.efi`)
				path := bytes.Clone(device[:42])
				for _, part := range []string{directory, "bootmgfw.efi"} {
					text := encodeEFI(part + "\x00")
					path = append(path, 4, 4)
					path = le.AppendUint16(path, uint16(len(text)+4))
					path = append(path, text...)
				}
				path = append(path, 0x7f, 0xff, 4, 0)
				option = append(option[:len(option)-len(device)], path...)
				le.PutUint16(option[4:], uint16(len(path)))
			case "dot-segment":
				option = bootFixture(esp, strings.Replace(loader, `\bootmgfw.efi`, `\.\bootmgfw.efi`, 1))
			}
			store.vars["Boot000a"] = option
			_, err := inspectInstanceBootEntry(store, esp, target)
			missing := variant == "backup" || variant == "description-only"
			if err == nil || errors.Is(err, errInstanceBootEntryMissing) != missing {
				t.Fatalf("missing=%t: %v", missing, err)
			}
		})
	}
}

func TestInstanceEFIRetriesReadbackOfListedButNotYetReadableEntry(t *testing.T) {
	store, state, target, _ := instanceEFIFixture(t)
	var pending []byte
	store.create = func(number uint16, option []byte) error {
		if number != 3 || pending != nil {
			t.Fatal("unexpected extra create")
		}
		pending = bytes.Clone(option)
		store.list = func(names []string) []string {
			store.list = func(names []string) []string {
				store.list = nil
				store.vars["Boot0003"] = pending
				return append(names, "Boot0003")
			}
			return append(names, "Boot0003")
		}
		return nil
	}
	entry, err := registerInstanceEFIStore(t.Context(), store, state, target)
	if err != nil || entry.name != "Boot0003" {
		t.Fatalf("readback: %s %v", entry.name, err)
	}
}

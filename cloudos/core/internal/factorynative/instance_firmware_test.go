package factorynative

import (
	"bytes"
	"strings"
	"testing"
)

func standaloneEFIFixture(t *testing.T) (*efiFixture, partition, InstanceBCDTarget, bootState) {
	t.Helper()
	store, state, target, _ := instanceEFIFixture(t)
	esp := state.disk.table.parts[0]
	delete(store.vars, "Boot0002")
	store.vars["BootOrder"] = []byte{1, 0, 0, 0}
	store.vars["Boot0001"] = bootFixture(esp, `\EFI\debian\shimx64.efi`)
	store.vars["Boot0003"] = instanceEFIOption(esp, instanceEFILoader(target))
	expected, err := inspectFirmwareMode(store, esp, false)
	if err != nil {
		t.Fatal(err)
	}
	return store.efiFixture, esp, target, expected
}

func TestStandaloneInstanceEFIWithoutWindowsManager(t *testing.T) {
	store, esp, target, expected := standaloneEFIFixture(t)
	if _, err := selectInstanceEFI(store, esp, target, nil); err == nil {
		t.Fatal("factory selection accepted missing Windows Boot Manager")
	}
	selected, err := selectStandaloneInstanceEFI(store, esp, target, nil, nil)
	if err != nil || selected.entry.name != "Boot0003" || selected.entry.num != 3 || !bytes.Equal(selected.entry.data, store.vars["Boot0003"]) {
		t.Fatalf("selection: %s %v", selected.entry.name, err)
	}
	store.vars["BootNext"] = []byte{3, 0}
	if _, err := selectInstanceEFIWithNext(store, esp, target, &expected, &selected.entry.num); err == nil {
		t.Fatal("factory readback accepted missing Windows Boot Manager")
	}
	after, err := selectStandaloneInstanceEFI(store, esp, target, &expected, &selected.entry.num)
	if err != nil || after.entry.name != selected.entry.name || !bytes.Equal(after.entry.data, selected.entry.data) || store.writes != 0 {
		t.Fatalf("readback: %s %v writes=%d", after.entry.name, err, store.writes)
	}
}

func TestStandaloneInstanceEFIReservesOrderAndSiblingSlots(t *testing.T) {
	store, esp, target, expected := standaloneEFIFixture(t)
	sibling := target
	sibling.InstanceID = strings.Repeat("c", 32)
	store.vars["Boot0002"] = instanceEFIOption(esp, instanceEFILoader(sibling))
	delete(store.vars, "Boot0003")
	selection, err := selectStandaloneInstanceEFI(store, esp, target, &expected, nil)
	if err != nil || selection.entry.name != "" || selection.free != 3 || store.writes != 0 {
		t.Fatalf("selection=%+v err=%v writes=%d", selection, err, store.writes)
	}
}

func TestStandaloneInstanceEFIRejectsUnsafeState(t *testing.T) {
	for _, fault := range []string{
		"target-esp", "invalid-binding", "foreign-cloud", "foreign-instance", "wrong-geometry",
		"not-current", "not-default", "unknown-current-loader", "in-order", "duplicate-order", "malformed-order",
		"unexpected-next", "missing-next", "wrong-next", "malformed-next", "foreign-readback", "lost-entry",
		"order-drift", "cloud-drift", "expected-next", "duplicate", "inactive-alias", "path-alias", "optional-data", "duplicate-windows",
	} {
		t.Run(fault, func(t *testing.T) {
			store, esp, target, snapshot := standaloneEFIFixture(t)
			loader := instanceEFILoader(target)
			other := esp
			other.id = target.CachePartUUID
			var expected *bootState
			var wantedNext *uint16
			switch fault {
			case "target-esp":
				target.ESPPartUUID = target.DiskGUID
				target.DiskGUID = esp.id
			case "invalid-binding":
				target.CachePartUUID = target.DiskGUID
			case "foreign-cloud":
				store.vars["Boot0001"] = bootFixture(other, `\EFI\debian\shimx64.efi`)
			case "foreign-instance":
				store.vars["Boot0003"] = bootFixture(other, loader)
			case "wrong-geometry":
				other = esp
				other.first++
				store.vars["Boot0003"] = bootFixture(other, loader)
			case "not-current":
				store.vars["BootCurrent"] = []byte{3, 0}
			case "not-default":
				store.vars["BootOrder"] = []byte{0, 0, 1, 0}
			case "unknown-current-loader":
				store.vars["Boot0001"] = bootFixture(esp, `\EFI\Other\shimx64.efi`)
			case "in-order":
				store.vars["BootOrder"] = []byte{1, 0, 3, 0}
			case "duplicate-order":
				store.vars["BootOrder"] = []byte{1, 0, 1, 0}
			case "malformed-order":
				store.vars["BootOrder"] = []byte{1, 0, 2}
			case "unexpected-next":
				store.vars["BootNext"] = []byte{3, 0}
			case "missing-next":
				wantedNext = new(uint16(3))
			case "wrong-next":
				wantedNext = new(uint16(3))
				store.vars["BootNext"] = []byte{1, 0}
			case "malformed-next":
				store.vars["BootNext"] = []byte{3}
			case "foreign-readback":
				wantedNext = new(uint16(1))
				store.vars["BootNext"] = []byte{1, 0}
			case "lost-entry":
				wantedNext = new(uint16(3))
				store.vars["BootNext"] = []byte{3, 0}
				delete(store.vars, "Boot0003")
			case "order-drift":
				expected = &snapshot
				store.vars["BootOrder"] = []byte{1, 0}
			case "cloud-drift":
				expected = &snapshot
				store.vars["Boot0001"][6]++
			case "expected-next":
				expected = &snapshot
				expected.next = new(uint16(3))
			case "duplicate":
				store.vars["Boot0004"] = bootFixture(esp, strings.ToUpper(loader))
			case "inactive-alias":
				store.vars["Boot0004"] = bootFixture(esp, strings.ToUpper(loader))
				store.vars["Boot0004"][0] = 0
			case "path-alias":
				store.vars["Boot0004"] = bootFixture(esp, strings.Replace(loader, `\Instances\`, `/Instances/./`, 1))
			case "optional-data":
				store.vars["Boot0003"] = append(store.vars["Boot0003"], 1)
			case "duplicate-windows":
				store.vars["Boot0004"] = bootFixture(esp, windowsEFI)
				store.vars["Boot0005"] = bootFixture(esp, windowsEFI)
			}
			selection, err := selectStandaloneInstanceEFI(store, esp, target, expected, wantedNext)
			if err == nil || selection.entry.name != "" || selection.free != 0 || store.writes != 0 {
				t.Fatalf("selection=%+v err=%v writes=%d", selection, err, store.writes)
			}
		})
	}
}

func TestInstanceEFIEntryIsExactAndNeverInPersistentOrder(t *testing.T) {
	registered := fixtureProfile(t)
	esp := partition{number: 1, first: 2048, count: 1024, id: registered.esp}
	target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	loader := `\EFI\CloudOS\Instances\` + target.PoolID + `\` + target.InstanceID + `\bootmgfw.efi`
	for _, test := range []string{"valid", "factory-only", "sibling", "duplicate", "inactive-duplicate", "optional-data", "in-order", "foreign-next", "wrong-esp", "not-cloud-current"} {
		t.Run(test, func(t *testing.T) {
			store := &efiFixture{vars: map[string][]byte{"BootCurrent": {1, 0}, "BootOrder": {1, 0, 2, 0}, "Boot0001": bootFixture(esp, `\EFI\CloudOS\shimx64.efi`), "Boot0002": bootFixture(esp, windowsEFI), "Boot0003": bootFixture(esp, loader)}}
			switch test {
			case "factory-only":
				delete(store.vars, "Boot0003")
			case "sibling":
				store.vars["Boot0003"] = bootFixture(esp, strings.Replace(loader, target.InstanceID, strings.Repeat("c", 32), 1))
			case "duplicate":
				store.vars["Boot0004"] = store.vars["Boot0003"]
			case "inactive-duplicate":
				store.vars["Boot0004"] = bootFixture(esp, strings.ToUpper(loader))
				store.vars["Boot0004"][0] = 0
			case "optional-data":
				store.vars["Boot0003"] = append(store.vars["Boot0003"], 1)
			case "in-order":
				store.vars["BootOrder"] = append(store.vars["BootOrder"], 3, 0)
			case "foreign-next":
				store.vars["BootNext"] = []byte{2, 0}
			case "wrong-esp":
				other := esp
				other.id = registered.cache
				store.vars["Boot0003"] = bootFixture(other, loader)
			case "not-cloud-current":
				store.vars["BootCurrent"] = []byte{9, 0}
			}
			entry, err := inspectInstanceBootEntry(store, esp, target)
			if (err == nil) != (test == "valid") || err == nil && entry.num != 3 || store.writes != 0 {
				t.Fatalf("entry=%+v err=%v writes=%d", entry, err, store.writes)
			}
		})
	}
}

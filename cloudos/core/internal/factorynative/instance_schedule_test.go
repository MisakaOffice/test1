package factorynative

import (
	"bytes"
	"fmt"
	"testing"
)

func TestStandaloneRegisterAndSchedule(t *testing.T) {
	store, state, target, loader := instanceEFIFixture(t)
	delete(store.vars, "Boot0002")
	store.vars["BootOrder"] = []byte{1, 0}
	esp := state.disk.table.parts[0]
	boot, err := inspectFirmwareMode(store, esp, false)
	if err != nil {
		t.Fatal(err)
	}
	state.firmware, state.windowsBoot = boot, 0
	if _, err := checkInstanceEFIStore(store, state, target); err == nil {
		t.Fatal("factory checks silently downgraded")
	}
	state.standalone = true
	store.create = func(number uint16, data []byte) error {
		store.vars[fmt.Sprintf("Boot%04X", number)] = bytes.Clone(data)
		return nil
	}
	entry, err := registerInstanceEFIStore(t.Context(), store, state, target)
	if err != nil || efiLoader(entry.data, esp) != loader {
		t.Fatal(entry, err)
	}
	if err := scheduleInstanceEFIStore(t.Context(), store, state, target, entry.name); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(store.vars["BootOrder"], []byte{1, 0}) || le.Uint16(store.vars["BootNext"]) != entry.num {
		t.Fatal("changed default or scheduled wrong instance")
	}
}

func TestScheduleOnlyRegisteredInstance(t *testing.T) {
	for _, fault := range []string{"", "wrong-receipt", "missing", "foreign-next", "duplicate-after", "replaced-after", "next-after", "order-after"} {
		t.Run(fault, func(t *testing.T) {
			store, state, target, loader := instanceEFIFixture(t)
			name := "Boot0003"
			option := instanceEFIOption(state.disk.table.parts[0], loader)
			store.vars[name] = bytes.Clone(option)
			switch fault {
			case "wrong-receipt":
				name = "Boot0002"
			case "missing":
				delete(store.vars, name)
			case "foreign-next":
				store.vars["BootNext"] = []byte{2, 0}
			case "duplicate-after":
				store.afterWrite = func() { store.vars["Boot0004"] = bytes.Clone(option) }
			case "replaced-after":
				store.afterWrite = func() { store.vars[name][6] = 'Z' }
			case "next-after":
				store.afterWrite = func() { store.vars["BootNext"] = []byte{2, 0} }
			case "order-after":
				store.afterWrite = func() { store.vars["BootOrder"] = []byte{1, 0} }
			}
			err := scheduleInstanceEFIStore(t.Context(), store, state, target, name)
			if (err == nil) != (fault == "") {
				t.Fatalf("schedule: %v", err)
			}
			if fault == "missing" || fault == "wrong-receipt" || fault == "foreign-next" {
				if store.writes != 0 {
					t.Fatal("wrote before preflight")
				}
				return
			}
			if store.writes != 1 {
				t.Fatal("expected exactly one BootNext write")
			}
			if fault == "" && (!bytes.Equal(store.vars["BootNext"], []byte{3, 0}) || !bytes.Equal(store.vars["BootOrder"], state.firmware.order)) {
				t.Fatal("wrong next/order")
			}
		})
	}
}

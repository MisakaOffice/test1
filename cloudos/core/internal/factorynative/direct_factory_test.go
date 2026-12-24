package factorynative

import (
	"bytes"
	"errors"
	"io/fs"
	"testing"

	"clouddesktop/cloudos/core/internal/baseline"
)

type factoryTicketFixture struct {
	*efiFixture
	failNext   bool
	readTicket func() ([]byte, error)
}

func (store factoryTicketFixture) createNext(number uint16) error {
	if store.failNext {
		return errors.New("firmware write failed")
	}
	return store.efiFixture.createNext(number)
}

func (store factoryTicketFixture) factoryTicket() ([]byte, error) {
	if store.readTicket != nil {
		return store.readTicket()
	}
	return store.read(factoryVariable + "-" + factoryVendor)
}

func TestFactoryBootNextFailureReleasesOnlyOurTicket(t *testing.T) {
	for _, scenario := range []string{"retry", "ambiguous", "changed-ticket", "foreign-next", "readback-lost", "wrong-entry"} {
		t.Run(scenario, func(t *testing.T) {
			fixture, state, _, _ := instanceEFIFixture(t)
			store := factoryTicketFixture{efiFixture: fixture.efiFixture, failNext: scenario != "ambiguous"}
			key := factoryVariable + "-" + factoryVendor
			option := bootFixture(state.disk.table.parts[0], factoryLoader)
			store.vars["Boot7E18"] = option
			ticket := append([]byte{1}, bytes.Repeat([]byte{8}, 32)...)
			switch scenario {
			case "changed-ticket":
				store.readTicket = func() ([]byte, error) { return []byte{3}, nil }
			case "readback-lost":
				store.readTicket = func() ([]byte, error) { return nil, fs.ErrPermission }
			case "foreign-next":
				store.vars["BootNext"] = []byte{2, 0}
			case "ambiguous":
				store.afterWrite = func() { store.vars["Boot7E18"] = []byte("changed") }
			case "wrong-entry":
				store.vars["Boot7E18"] = []byte("foreign")
			}
			if err := armFactoryBoot(store, state, option, ticket); err == nil {
				t.Fatal("unexpected success")
			}
			switch scenario {
			case "retry":
				if store.vars[key] != nil || store.vars["BootNext"] != nil {
					t.Fatal("definite failure left a blocking ticket")
				}
				store.failNext = false
				if err := armFactoryBoot(store, state, option, ticket); err != nil || !bytes.Equal(store.vars[key], ticket) || !bytes.Equal(store.vars["BootNext"], []byte{0x18, 0x7e}) {
					t.Fatalf("retry failed: %v", err)
				}
			case "foreign-next", "wrong-entry":
				if store.writes != 0 {
					t.Fatal("firmware changed before scheduling")
				}
			default:
				if store.vars[key] == nil {
					t.Fatal("removed unverified or pending ticket")
				}
			}
		})
	}
}

func TestFactoryDirectSelection(t *testing.T) {
	catalog := baseline.Catalog{Latest: 3, Published: 3, Active: &baseline.WorkingLayer{Role: baseline.NormalRole, Parent: 3}, Versions: []baseline.Version{{ID: 0}, {ID: 3}}}
	if !directEligible("baseline-start", catalog) {
		t.Fatal("current V1 restore was rejected")
	}
	for _, verb := range []string{"baseline-update", "baseline-repair", "baseline-resume", "baseline-status"} {
		if directEligible(verb, catalog) {
			t.Fatal(verb)
		}
	}
	catalog.Draft = &baseline.Draft{}
	if directEligible("baseline-start", catalog) {
		t.Fatal("draft")
	}
	catalog.Draft = nil
	catalog.Active.Parent = 2
	if directEligible("baseline-start", catalog) {
		t.Fatal("stale active")
	}
	catalog.Active.Parent = 3
	catalog.Versions[1].Parent = 1
	if directEligible("baseline-start", catalog) {
		t.Fatal("unsupported ancestry")
	}
}

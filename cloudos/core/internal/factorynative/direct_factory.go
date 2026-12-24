package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"

	"clouddesktop/cloudos/core/internal/baseline"
)

const factoryEntry = 0x7e18
const factoryVariable = "CloudOSFactoryOnce"
const factoryVendor = "62da17aa-7b10-4a1e-ae22-84369c10ac57"
const factoryLoader = `\EFI\CloudOS\FactoryDirect\factory.efi`

type factoryFirmware interface {
	efiStore
	factoryTicket() ([]byte, error)
}

func armFactoryBoot(store factoryFirmware, state identity, option, ticket []byte) error {
	if got, err := store.read("Boot7E18"); err != nil || !bytes.Equal(got, option) {
		return errors.Join(errors.New("factory entry readback failed"), err)
	}
	if _, err := store.read("BootNext"); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(errors.New("BootNext already exists or cannot be checked"), err)
	}
	if err := store.createVendor(factoryVariable, factoryVendor, ticket); err != nil {
		return err
	}
	if got, err := store.factoryTicket(); err != nil || !bytes.Equal(got, ticket) {
		return errors.Join(errors.New("factory ticket readback failed"), err)
	}
	if err := store.createNext(factoryEntry); err != nil {
		if _, nextErr := store.read("BootNext"); !errors.Is(nextErr, fs.ErrNotExist) {
			return fmt.Errorf("factory BootNext uncertain; do not reboot: %w", err)
		}
		if got, readErr := store.factoryTicket(); readErr != nil || !bytes.Equal(got, ticket) {
			return errors.Join(errors.New("factory ticket changed during failed handoff"), err, readErr)
		}
		return errors.Join(err, store.deleteVendor(factoryVariable, factoryVendor))
	}
	after, err := inspectFirmware(store, state.disk.table.parts[0])
	if err != nil || after.next == nil || *after.next != factoryEntry || !sameBoot(state.firmware, after) {
		return errors.Join(fmt.Errorf("factory BootNext or BootOrder readback failed: %x; do not reboot", after.order), err)
	}
	if got, err := store.read("Boot7E18"); err != nil || !bytes.Equal(got, option) {
		return errors.Join(errors.New("factory entry changed; do not reboot"), err)
	}
	return nil
}

func directEligible(verb string, catalog baseline.Catalog) bool {
	if verb != "baseline-start" || catalog.Pending != nil || catalog.Draft != nil || catalog.Active == nil ||
		catalog.Active.Role != baseline.NormalRole || catalog.Active.Parent != catalog.Latest ||
		catalog.Latest == 0 || catalog.Latest != catalog.Published {
		return false
	}
	top, ok := catalog.Lookup(catalog.Latest)
	return ok && top.Parent == 0
}

package factorynative

import (
	"context"
	"errors"
	"fmt"

	"clouddesktop/cloudos/core/internal/baseline"
)

func (store versionStorage) repair(ctx context.Context, catalog baseline.Catalog, result *VersionResult) error {
	if _, err := store.host.checkOuter(ctx, store.state, outerQuickLogBytes); err == nil {
		return errors.New("WINCACHE is clean; nothing to repair")
	} else if !errors.Is(err, ErrCacheRecoverable) {
		return maintenanceError(err)
	}
	if catalog.Active == nil {
		return errors.New("no active Windows working layer; nothing can boot for repair")
	}
	firmware := linuxEFI{}
	if err := writeRepairIntent(firmware, store.host.registered.systemID); err != nil {
		return err
	}
	if err := store.host.schedule(ctx, store.state); err != nil {
		return errors.Join(fmt.Errorf("repair intent cleared; firmware handoff unconfirmed: %w", err), clearRepairIntent(firmware))
	}
	result.Verification = "repair-handoff"
	result.BootNext = fmt.Sprintf("%04X", store.state.windowsBoot)
	result.BootSlot = string(baseline.V0)
	if catalog.Active.Parent != 0 {
		result.BootSlot = string(baseline.V1)
	}
	return nil
}

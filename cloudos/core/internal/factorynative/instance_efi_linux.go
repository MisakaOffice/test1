package factorynative

import (
	"context"
	"fmt"
	"strings"
)

func (store linuxEFI) createBootEntry(number uint16, data []byte) error {
	return store.createVendor(fmt.Sprintf("Boot%04X", number), strings.TrimPrefix(globalEFI, "-"), data)
}

func preflightInstanceEFI(state identity, target InstanceBCDTarget) error {
	if err := checkEFIFS(); err != nil {
		return err
	}
	return preflightInstanceEFIStore(linuxEFI{}, state, target)
}

func registerInstanceEFI(ctx context.Context, state identity, target InstanceBCDTarget) (bootEntry, error) {
	if err := checkEFIFS(); err != nil {
		return bootEntry{}, err
	}
	return registerInstanceEFIStore(ctx, linuxEFI{}, state, target)
}

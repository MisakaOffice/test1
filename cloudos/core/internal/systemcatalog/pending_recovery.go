package systemcatalog

import "errors"

func (catalog Catalog) RecoverPending(expected Operation) error {
	if !validHex(expected.InstanceID, 16) || (expected.Kind != "enroll" && expected.Kind != "delete" && expected.Kind != "win-save" && expected.Kind != "win-discard") {
		return errors.New("invalid pending recovery operation")
	}
	if catalog.BackingDir == "" {
		return errors.New("pending recovery requires a verified separate image pool")
	}
	return catalog.withStore(true, false, func(store *store, state *state) error {
		if state.PoolID == "" || state.Pending == nil || state.Pending.Operation != expected {
			return errors.New("未决事务已变化，请刷新后重新确认")
		}
		return store.recover(state)
	})
}

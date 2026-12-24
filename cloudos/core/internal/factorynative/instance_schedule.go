package factorynative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
)

func scheduleInstanceEFIStore(ctx context.Context, store efiStore, state identity, target InstanceBCDTarget, receipt string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	before, err := checkInstanceEFIStore(store, state, target)
	if err != nil {
		return err
	}
	entry := before.entry
	if entry.name == "" || entry.name != receipt {
		return errors.New("启动项与所选实例的部署回执不匹配")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, _ = normalizeFirmwareTimeout(store)
	if err := store.createNext(entry.num); err != nil {
		return fmt.Errorf("无法确认一次性启动项写入；请勿重启：%w", err)
	}
	after, err := state.selectInstanceEntry(store, target, &entry.num)
	if err != nil {
		return fmt.Errorf("一次性启动交接回读失败；请勿重启：%w", err)
	}
	if after.entry.name != entry.name || !bytes.Equal(after.entry.data, entry.data) {
		return errors.New("实例启动项已改变；请勿重启")
	}
	return nil
}

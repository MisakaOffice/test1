package factorynative

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"time"
)

type instanceEFIStore interface {
	efiStore
	createBootEntry(uint16, []byte) error
}

func checkInstanceEFIStore(store efiStore, state identity, target InstanceBCDTarget) (instanceEFISelection, error) {
	registered, _, err := target.binding()
	if err != nil {
		return instanceEFISelection{}, err
	}
	if err := validateOuter(registered, state.disk.table); err != nil {
		return instanceEFISelection{}, err
	}
	if state.next != nil || state.windowsBoot != state.firmware.windows.num {
		return instanceEFISelection{}, errors.New("已核验的状态中存在一次性启动请求或不一致的 Windows 启动项")
	}
	return state.selectInstanceEntry(store, target, nil)
}

func (state identity) selectInstanceEntry(store efiStore, target InstanceBCDTarget, next *uint16) (instanceEFISelection, error) {
	selectEntry := selectInstanceEFIWithNext
	if state.standalone {
		selectEntry = selectStandaloneInstanceEFI
	}
	return selectEntry(store, state.disk.table.parts[0], target, &state.firmware, next)
}

func preflightInstanceEFIStore(store efiStore, state identity, target InstanceBCDTarget) error {
	_, err := checkInstanceEFIStore(store, state, target)
	return err
}

func instanceEFIOption(esp partition, loader string) []byte {
	path := le.AppendUint32([]byte{4, 1, 42, 0}, esp.number)
	path = le.AppendUint64(path, esp.first)
	path = le.AppendUint64(path, esp.count)
	path = append(path, esp.id[:]...)
	path = append(path, 2, 2, 4, 4)
	text := encodeEFI(loader + "\x00")
	path = le.AppendUint16(path, uint16(len(text)+4))
	path = append(path, text...)
	path = append(path, 0x7f, 0xff, 4, 0)
	option := le.AppendUint16(le.AppendUint32(nil, 1), uint16(len(path)))
	option = append(option, encodeEFI("CloudOS Windows Instance\x00")...)
	return append(option, path...)
}

func registerInstanceEFIStore(ctx context.Context, store instanceEFIStore, state identity, target InstanceBCDTarget) (bootEntry, error) {
	if err := ctx.Err(); err != nil {
		return bootEntry{}, err
	}
	selection, err := checkInstanceEFIStore(store, state, target)
	if err != nil {
		return bootEntry{}, err
	}
	if err := ctx.Err(); err != nil {
		return bootEntry{}, err
	}
	if selection.entry.name != "" {
		return selection.entry, nil
	}
	option := instanceEFIOption(state.disk.table.parts[0], instanceEFILoader(target))
	if err := store.createBootEntry(selection.free, option); err != nil {
		return bootEntry{}, err
	}
	for attempt := range 3 {
		if err := ctx.Err(); err != nil {
			return bootEntry{}, err
		}
		after, err := checkInstanceEFIStore(store, state, target)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return bootEntry{}, err
		}
		if after.entry.name != "" {
			if after.entry.num == selection.free && bytes.Equal(after.entry.data, option) {
				return after.entry, nil
			}
			break
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return bootEntry{}, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	return bootEntry{}, errors.New("未能读回并确认新登记的实例 UEFI 启动项")
}

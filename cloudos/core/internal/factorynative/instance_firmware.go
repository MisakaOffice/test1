package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"strings"
)

var errInstanceBootEntryMissing = errors.New("尚未登记指向本实例的 UEFI 启动项；不会改用工厂 Windows 启动项")

func instanceEFILoader(target InstanceBCDTarget) string {
	return `\EFI\CloudOS\Instances\` + target.PoolID + `\` + target.InstanceID + `\bootmgfw.efi`
}

type instanceEFISelection struct {
	entry bootEntry
	free  uint16
}

func inspectInstanceBootEntry(store efiStore, esp partition, target InstanceBCDTarget) (bootEntry, error) {
	selection, err := selectInstanceEFI(store, esp, target, nil)
	if err == nil && selection.entry.name == "" {
		err = errInstanceBootEntryMissing
	}
	return selection.entry, err
}

func selectInstanceEFI(store efiStore, esp partition, target InstanceBCDTarget, expected *bootState) (instanceEFISelection, error) {
	return selectInstanceEFIWithNext(store, esp, target, expected, nil)
}

func selectStandaloneInstanceEFI(store efiStore, esp partition, target InstanceBCDTarget, expected *bootState, wantedNext *uint16) (instanceEFISelection, error) {
	return selectInstanceEFIMode(store, esp, target, expected, wantedNext, false)
}

func selectInstanceEFIWithNext(store efiStore, esp partition, target InstanceBCDTarget, expected *bootState, wantedNext *uint16) (instanceEFISelection, error) {
	return selectInstanceEFIMode(store, esp, target, expected, wantedNext, true)
}

func selectInstanceEFIMode(store efiStore, esp partition, target InstanceBCDTarget, expected *bootState, wantedNext *uint16, requireWindows bool) (instanceEFISelection, error) {
	var selection instanceEFISelection
	if _, _, err := target.binding(); err != nil {
		return selection, err
	}
	if esp.id != target.ESPPartUUID {
		return selection, errors.New("引导分区不属于此实例所在的磁盘")
	}
	loader := instanceEFILoader(target)
	encoded := encodeEFI(loader)
	used := make([]bool, 1<<16)
	state, err := inspectFirmwareEntries(store, esp, requireWindows, func(entry bootEntry) error {
		used[entry.num] = true
		if !strings.EqualFold(efiLoader(entry.data, esp), loader) {
			if mentionsInstanceEFI(entry.data, loader, encoded) {
				return errors.New("发现指向本实例路径但无法验证的 UEFI 启动项")
			}
			return nil
		}
		if selection.entry.name != "" {
			return errors.New("存在多个指向该实例的 UEFI 启动项")
		}
		_, path, _ := takeEFIText(entry.data[6:])
		if entry.name != fmt.Sprintf("Boot%04X", entry.num) || le.Uint32(entry.data) != 1 || int(le.Uint16(entry.data[4:])) != len(path) || path[0] != 4 || path[1] != 1 {
			return errors.New("该实例 UEFI 启动项不是独立的 GPT 文件路径，或带有额外启动参数")
		}
		selection.entry = entry
		return nil
	})
	if err != nil {
		return instanceEFISelection{}, err
	}
	if state.cloud.name == "" || le.Uint16(state.current) != state.cloud.num {
		return instanceEFISelection{}, errors.New("CloudOS 不是当前及默认启动项")
	}
	if wantedNext == nil {
		if state.next != nil {
			return instanceEFISelection{}, errors.New("已有一次性启动请求")
		}
	} else if state.next == nil || *state.next != *wantedNext || selection.entry.name == "" || selection.entry.num != *wantedNext {
		return instanceEFISelection{}, errors.New("一次性启动请求与本实例启动项不一致")
	}
	if expected != nil && (expected.next != nil || !sameBoot(state, *expected)) {
		return instanceEFISelection{}, errors.New("固件状态与已核验的启动配置不一致")
	}
	for offset := 0; offset < len(state.order); offset += 2 {
		number := le.Uint16(state.order[offset:])
		used[number] = true
		if selection.entry.name != "" && number == selection.entry.num {
			return instanceEFISelection{}, errors.New("实例启动项不能出现在常规启动顺序中")
		}
	}
	if selection.entry.name != "" {
		return selection, nil
	}
	for number, occupied := range used {
		if !occupied {
			selection.free = uint16(number)
			return selection, nil
		}
	}
	return instanceEFISelection{}, errors.New("没有可用的 UEFI 启动项编号")
}

func mentionsInstanceEFI(data []byte, loader string, encoded []byte) bool {
	if len(data) < 6 {
		return false
	}
	_, nodes, ok := takeEFIText(data[6:])
	if !ok || len(nodes) < int(le.Uint16(data[4:])) {
		nodes = data[6:]
	}
	for rest := nodes; len(rest) >= len(encoded); {
		start := bytes.Index(rest, []byte{'\\', 0})
		if start < 0 || len(rest)-start < len(encoded) {
			break
		}
		candidate := rest[start : start+len(encoded)]
		tail := rest[start+len(encoded):]
		if bytes.EqualFold(candidate, encoded) && (len(tail) < 2 || le.Uint16(tail) == 0) {
			return true
		}
		rest = rest[start+2:]
	}
	want := strings.ReplaceAll(loader, `\`, "/")
	var components []string
	for len(nodes) >= 4 {
		size := int(le.Uint16(nodes[2:]))
		if size < 4 || size > len(nodes) {
			break
		}
		if nodes[0] == 4 && nodes[1] == 4 {
			text, _, valid := takeEFIText(nodes[4:size])
			if valid {
				components = append(components, strings.ReplaceAll(text, `\`, "/"))
			}
		} else if len(components) != 0 {
			if strings.EqualFold(path.Join(components...), want) {
				return true
			}
			components = components[:0]
		}
		nodes = nodes[size:]
	}
	return len(components) != 0 && strings.EqualFold(path.Join(components...), want)
}

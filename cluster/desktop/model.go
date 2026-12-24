package main

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"clouddesktop/shared/fleet"
)

type filter struct {
	query, group, status string
	first, last, sortBy  string
	byIP, descending     bool
}

func (criteria filter) rangeError() string {
	if !criteria.byIP {
		return ""
	}
	start, stop := parseIP(criteria.first), parseIP(criteria.last)
	if criteria.first != "" && !start.Is4() || criteria.last != "" && !stop.Is4() {
		return "请输入有效的 IPv4 地址"
	}
	if start.IsValid() && stop.IsValid() && start.Compare(stop) > 0 {
		return "起始 IP 不能大于结束 IP"
	}
	return ""
}

func parseIP(value string) netip.Addr {
	address, _ := netip.ParseAddr(strings.TrimSpace(value))
	return address.Unmap()
}

func groupName(group string) string {
	if group == "" {
		return "未分组"
	}
	return group
}

func nameOf(terminal fleet.Terminal) string {
	if terminal.Name != "" {
		return terminal.Name
	}
	if terminal.Inventory.Hostname != "" {
		return terminal.Inventory.Hostname
	}
	return fmt.Sprintf("终端 #%d", terminal.ID)
}

func (criteria filter) match(terminals []fleet.Terminal) []fleet.Terminal {
	if criteria.rangeError() != "" {
		return nil
	}
	start, stop := parseIP(criteria.first), parseIP(criteria.last)
	query := strings.ToLower(strings.TrimSpace(criteria.query))
	var rows []fleet.Terminal
	for _, terminal := range terminals {
		if criteria.status == "在线" && !terminal.Online || criteria.status == "离线" && terminal.Online {
			continue
		}
		if criteria.group != "" && criteria.group != "全部分组" && criteria.group != groupName(terminal.Group) {
			continue
		}
		info := terminal.Inventory
		if criteria.byIP && (start.IsValid() || stop.IsValid()) {
			address := parseIP(info.IP)
			if !address.Is4() || start.IsValid() && address.Compare(start) < 0 || stop.IsValid() && address.Compare(stop) > 0 {
				continue
			}
		}
		if !criteria.byIP && query != "" && !strings.Contains(strings.ToLower(strings.Join([]string{
			nameOf(terminal), info.Hostname, info.IP, info.MAC, info.OS, info.Version, terminal.Group,
			cellValue(terminal, "设备类型"), cellValue(terminal, "云桌面版本"), cellValue(terminal, "GuestTool版本"),
		}, " ")), query) {
			continue
		}
		rows = append(rows, terminal)
	}
	if criteria.sortBy != "" {
		slices.SortStableFunc(rows, func(left, right fleet.Terminal) int {
			if criteria.descending {
				left, right = right, left
			}
			switch criteria.sortBy {
			case "设备IP":
				return parseIP(left.Inventory.IP).Compare(parseIP(right.Inventory.IP))
			case "最近心跳":
				return left.LastSeen.Compare(right.LastSeen)
			}
			return strings.Compare(strings.ToLower(cellValue(left, criteria.sortBy)), strings.ToLower(cellValue(right, criteria.sortBy)))
		})
	}
	return rows
}

func targets(rows []fleet.Terminal, selected map[int64]bool) []int64 {
	var ids []int64
	for _, terminal := range rows {
		if selected[terminal.ID] {
			ids = append(ids, terminal.ID)
		}
	}
	return ids
}

var actions = map[string]string{
	"lan_sender": "准备同传发送端", "lan_receiver": "准备同传接收端",
	"cancel": "取消任务", "acknowledge": "人工核对",
	"boot_system": "启动系统", "enter_cloudos": "返回 CloudOS", "pair": "生成配对码", "revoke": "撤销绑定",
	"shutdown": "关机", "reboot": "重启", "notify": "发送通知", "assist": "请求协助",
	"cancel_shutdown": "取消关机 / 重启", "wake": "网络唤醒", "rename": "重命名", "group": "调整分组", "remove": "移除终端",
}

type draft struct {
	ids                           []int64
	terminals                     []fleet.Terminal
	kind, minutes, message, value string
	singleRow                     bool
	fastPower                     bool
	alias, mode                   string
	tasks                         []fleet.Task
	binding                       fleet.Binding
	job                           fleet.Task
	checked                       bool
	imageSource                   imageEntry
}

func (form draft) supportsFastPower() bool {
	if form.kind != "reboot" && form.kind != "shutdown" || len(form.terminals) == 0 {
		return false
	}
	for _, device := range form.terminals {
		if device.InstanceID != "cloudos" || !slices.Contains(device.Capabilities, "fast_power") {
			return false
		}
	}
	return true
}

func (form draft) command() (fleet.Command, error) {
	command := fleet.Command{IDs: slices.Clone(form.ids), Type: form.kind}
	if len(command.IDs) == 0 {
		return fleet.Command{}, errors.New("请先选择终端")
	}
	if len(command.IDs) > 512 {
		return fleet.Command{}, errors.New("单次命令最多选择 512 台终端")
	}
	switch form.kind {
	case "boot_system":
		alias := strings.TrimSpace(form.alias)
		if alias == "" || len(alias) > 128 || strings.IndexFunc(alias, unicode.IsControl) >= 0 {
			return fleet.Command{}, errors.New("请输入统一别名，限 128 字节，不能包含控制字符")
		}
		if form.mode != "restore" && form.mode != "persist" {
			return fleet.Command{}, errors.New("请选择还原模式或持久模式")
		}
		command.Payload = fleet.Payload{Alias: alias, Mode: form.mode}
	case "shutdown", "reboot":
		if form.fastPower {
			command.Payload.DelaySeconds = fleet.FastPowerSeconds
			break
		}
		minutes, err := strconv.Atoi(strings.TrimSpace(form.minutes))
		if err != nil || minutes < 1 || minutes > 60 {
			return fleet.Command{}, errors.New("请输入 1 至 60 之间的整数分钟")
		}
		command.Payload.DelaySeconds = minutes * 60
	case "notify", "assist":
		command.Payload.Message = strings.TrimSpace(form.message)
		if len(command.Payload.Message) > 1024 || strings.IndexFunc(command.Payload.Message, unicode.IsControl) >= 0 {
			return fleet.Command{}, errors.New("消息限 1024 字节，不能包含换行或控制字符")
		}
		if form.kind == "notify" && command.Payload.Message == "" {
			return fleet.Command{}, errors.New("请输入通知内容")
		}
	case "cancel_shutdown", "wake", "enter_cloudos":
	default:
		return fleet.Command{}, errors.New("不支持的操作")
	}
	if len(form.terminals) > 0 {
		command.IDs = nil
		for _, device := range form.terminals {
			if slices.Contains(form.ids, device.ID) && form.check(device).eligible() {
				command.IDs = append(command.IDs, device.ID)
			}
		}
		if len(command.IDs) == 0 {
			return fleet.Command{}, errors.New("没有通过预检的终端，请核对清单、绑定和在线状态")
		}
	}
	return command, nil
}

func (form draft) edits() ([]fleet.Edit, error) {
	value := strings.TrimSpace(form.value)
	if len(value) > 128 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return nil, errors.New("名称或分组限 128 字节，不能包含控制字符")
	}
	if len(form.terminals) == 0 {
		return nil, errors.New("请先选择终端")
	}
	if form.kind == "rename" && (len(form.terminals) != 1 || value == "") {
		return nil, errors.New("请为单台终端输入新名称")
	}
	var edits []fleet.Edit
	for _, terminal := range form.terminals {
		edit := fleet.Edit{ID: terminal.ID, Name: terminal.Name, Group: terminal.Group}
		switch form.kind {
		case "rename":
			edit.Name = value
		case "group":
			edit.Group = value
		case "remove":
			edit.Remove = true
		default:
			return nil, errors.New("不支持的编辑")
		}
		edits = append(edits, edit)
	}
	return edits, nil
}

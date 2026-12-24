package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
)

func environment(value string) string {
	switch value {
	case "cloudos":
		return "CloudOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	}
	return value
}

func modeName(value string) string {
	switch value {
	case "restore":
		return "还原"
	case "persist":
		return "持久"
	}
	return value
}

func publicConnection(device fleet.Terminal) string {
	if value := strings.TrimSpace(device.Inventory.PublicConnection); value != "" {
		return value
	}
	if !device.Online {
		return ""
	}
	return "局域网"
}

func deviceType(device fleet.Terminal) string {
	if value := strings.TrimSpace(device.Inventory.DeviceType); value != "" {
		return value
	}
	if device.Inventory.OS == "cloudos" {
		return "TCI"
	}
	hardware := strings.ToLower(strings.Join([]string{device.Inventory.Board, device.Inventory.GPU, device.Inventory.CPU}, " "))
	for _, marker := range []string{"vmware", "virtualbox", "qemu", "kvm", "hyper-v", "xen", "parallels", "bochs"} {
		if strings.Contains(hardware, marker) {
			return "虚拟机"
		}
	}
	if strings.TrimSpace(device.Inventory.Board) != "" {
		return "物理机"
	}
	return ""
}

func ipMode(device fleet.Terminal) string {
	switch strings.ToLower(strings.TrimSpace(device.Inventory.IPMode)) {
	case "auto", "automatic", "dhcp":
		return "自动"
	case "manual", "static":
		return "手动"
	default:
		return device.Inventory.IPMode
	}
}

func cloudOSVersion(device fleet.Terminal) string {
	if device.Inventory.OS != "cloudos" {
		return ""
	}
	if value := strings.TrimSpace(device.Inventory.CloudOSVersion); value != "" {
		return value
	}
	return device.Inventory.AgentVersion
}

func guestToolVersion(device fleet.Terminal) string {
	if device.Inventory.OS == "cloudos" {
		return ""
	}
	return device.Inventory.AgentVersion
}

func systemMeta(system fleet.System) string {
	var parts []string
	for _, value := range []string{system.ID, system.Revision, modeName(system.Mode)} {
		if value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, " · ")
}

func currentSystem(device fleet.Terminal) fleet.System {
	for _, system := range device.Systems {
		if device.InstanceID != "" && system.ID == device.InstanceID && system.OS == device.Inventory.OS {
			return system
		}
	}
	return fleet.System{}
}

func systemInfo(system fleet.System) string {
	var parts []string
	for _, value := range []string{environment(system.OS), system.ID, system.Name, system.Alias, system.Revision, modeName(system.Mode)} {
		if value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, " · ")
}

func switching(kind string) bool {
	return kind == "boot_system" || kind == "enter_cloudos"
}

func activeTask(status string) bool {
	switch status {
	case "pending", "queued", "running", "sending", "waiting_cloudos", "waiting_guest":
		return true
	}
	return false
}

type preflight struct {
	stage, reason string
}

func (result preflight) eligible() bool {
	switch result.stage {
	case "直接执行", "需重启", "请求唤醒", "待确认":
		return true
	}
	return false
}

var cloudBinding = fleet.Binding{OS: "cloudos", InstanceID: "cloudos"}

func changesBoot(kind string) bool {
	return switching(kind) || kind == "reboot" || kind == "shutdown" || kind == "lan_sender" || kind == "lan_receiver"
}

func (form draft) checkConflict(device fleet.Terminal, result preflight) preflight {
	if !changesBoot(form.kind) {
		return result
	}
	for _, task := range form.tasks {
		if task.TerminalID != device.ID || !changesBoot(task.Type) {
			continue
		}
		scheduled := task.Status == "scheduled" && time.Now().Before(task.UpdatedAt.Add(time.Duration(task.Payload.DelaySeconds+20)*time.Second))
		if activeTask(task.Status) || task.Status == "uncertain" || scheduled {
			return preflight{"冲突", fmt.Sprintf("任务 #%d %s，请先核对", task.ID, taskStage(task))}
		}
	}
	return result
}

func (form draft) check(device fleet.Terminal) preflight {
	osName := device.Inventory.OS
	if form.kind == "wake" {
		return preflight{"请求唤醒", "发送不代表已开机"}
	}
	if !device.Online {
		return preflight{"已阻止", "终端离线，不会排队 · 最近心跳 " + stamp(device.LastSeen)}
	}
	if !switching(form.kind) {
		legacy := device.InstanceID == "legacy" || device.InstanceID == ""
		if osName == "cloudos" && (form.kind == "notify" || form.kind == "assist") ||
			(!legacy || len(device.Capabilities) > 0 || osName == "cloudos") && !slices.Contains(device.Capabilities, form.kind) {
			return preflight{"不支持", "当前环境未提供该操作"}
		}
		if len(device.Capabilities) == 0 {
			return form.checkConflict(device, preflight{"待确认", "旧客户端未上报能力，以回执为准"})
		}
		return form.checkConflict(device, preflight{"直接执行", "已上报能力"})
	}
	if !slices.Contains(device.Bindings, cloudBinding) {
		return preflight{"不支持", "CloudOS 未绑定"}
	}
	target := fleet.System{}
	if form.kind == "boot_system" {
		alias := strings.TrimSpace(form.alias)
		if alias == "" {
			return preflight{"待选择", "请输入统一别名"}
		}
		matches := 0
		for _, system := range device.Systems {
			if strings.EqualFold(system.Alias, alias) {
				matches++
				target = system
			}
		}
		if matches > 1 {
			return preflight{"冲突", "本机有多个同别名系统"}
		}
		if matches == 0 || target.Alias != alias {
			return preflight{"不支持", "找不到该统一别名，请核对大小写"}
		}
		if target.BlockedReason != "" {
			return preflight{"已阻止", target.ID + " · " + target.BlockedReason}
		}
		if !validGuest(target) || !slices.Contains(device.Bindings, fleet.Binding{OS: target.OS, InstanceID: target.ID}) {
			return preflight{"不支持", "目标实例未绑定：" + target.ID}
		}
		if strings.TrimSpace(target.Revision) == "" {
			return preflight{"已阻止", target.ID + " 缺少映像修订号"}
		}
		if target.Mode != form.mode || (target.Mode != "restore" && target.Mode != "persist") {
			return preflight{"冲突", "模式不符 · 要求" + modeName(form.mode) + " · 清单：" + systemInfo(target)}
		}
	}
	destination := "CloudOS"
	if form.kind == "boot_system" {
		destination = systemInfo(target)
	}
	if osName == "cloudos" {
		if form.kind == "enter_cloudos" {
			return preflight{"跳过", "已在 CloudOS"}
		}
		if !slices.Contains(device.Capabilities, "boot_system") {
			return preflight{"不支持", "CloudOS 未上报启动能力"}
		}
		return form.checkConflict(device, preflight{"直接执行", destination})
	}
	if (osName != "windows" && osName != "linux") || device.InstanceID == "" || !slices.Contains(device.Bindings, fleet.Binding{OS: osName, InstanceID: device.InstanceID}) {
		return preflight{"不支持", "当前实例未绑定或环境未知"}
	}
	if form.kind == "boot_system" && target.OS == osName && target.ID == device.InstanceID {
		return preflight{"跳过", "当前实例与模式已满足目标"}
	}
	if !slices.Contains(device.Capabilities, "enter_cloudos") {
		return preflight{"不支持", "当前 Guestool 不支持返回 CloudOS"}
	}
	return form.checkConflict(device, preflight{"需重启", destination})
}

func validGuest(system fleet.System) bool {
	return system.ID != "" && !strings.EqualFold(system.ID, "cloudos") && !strings.EqualFold(system.ID, "legacy") && (system.OS == "windows" || system.OS == "linux")
}

type bindingService interface {
	Pair(context.Context, fleet.PairRequest) (fleet.PairCode, error)
	Revoke(context.Context, fleet.PairRequest) error
}

type resolutionService interface {
	Resolve(context.Context, int64, string) error
}

func resolutionAction(status string) string {
	switch status {
	case "queued":
		return "cancel"
	case "uncertain":
		return "acknowledge"
	}
	return ""
}

func (form draft) resolving() bool {
	return form.kind == "cancel" || form.kind == "acknowledge"
}

func (form draft) validateResolution(tasks []fleet.Task) error {
	if form.kind == "acknowledge" && !form.checked {
		return errors.New("请先核对终端的实际状态，再确认解除阻塞")
	}
	for _, task := range tasks {
		if task.ID > 0 && task.ID == form.job.ID && task.TerminalID == form.job.TerminalID && task.Batch == form.job.Batch && resolutionAction(task.Status) == form.kind {
			return nil
		}
	}
	return errors.New("任务已变化，请刷新后重新核对")
}

func (form draft) choices() []fleet.Binding {
	if len(form.terminals) != 1 || len(form.ids) != 1 || form.ids[0] != form.terminals[0].ID {
		return nil
	}
	device := form.terminals[0]
	if form.kind == "revoke" {
		return device.Bindings
	}
	var options []fleet.Binding
	if !slices.Contains(device.Bindings, cloudBinding) {
		options = append(options, cloudBinding)
	}
	for _, system := range device.Systems {
		binding := fleet.Binding{OS: system.OS, InstanceID: system.ID}
		bound := slices.ContainsFunc(device.Bindings, func(existing fleet.Binding) bool { return existing.InstanceID == system.ID })
		if validGuest(system) && !bound && !slices.Contains(options, binding) {
			options = append(options, binding)
		}
	}
	return options
}

func (form draft) pairRequest() (fleet.PairRequest, error) {
	if !form.singleRow || form.binding.InstanceID == "" || !slices.Contains(form.choices(), form.binding) {
		return fleet.PairRequest{}, errors.New("请选择这台终端的有效实例")
	}
	return fleet.PairRequest{ID: form.ids[0], OS: form.binding.OS, InstanceID: form.binding.InstanceID}, nil
}

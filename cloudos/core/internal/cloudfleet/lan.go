package cloudfleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/lancontrol"
	"clouddesktop/cloudos/core/internal/nativegate"
	"clouddesktop/shared/fleet"
)

const lanIdleSummary = "未进入同传模式"

var ErrLANUncertain = errors.New("同传准备已尝试，状态未核实，请在本机检查，勿自动重试")

type lanAdapter struct {
	run       fleetExecutor
	inventory func(context.Context) ([]fleet.System, error)
}

func PrepareLAN(ctx context.Context, role string, target fleet.Payload) (string, error) {
	return (lanAdapter{run: runFleetRuntime, inventory: Inventory}).prepare(ctx, role, target)
}

func LANStatus(ctx context.Context) (string, error) {
	return (lanAdapter{run: runFleetRuntime}).status(ctx)
}

func (adapter lanAdapter) prepare(ctx context.Context, role string, target fleet.Payload) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if role != "sender" && role != "receiver" || !executorValidID(target.InstanceID) || !validText(target.Alias, 128) || target.Mode != "restore" && target.Mode != "persist" || target.Message != "" || target.DelaySeconds != 0 {
		return "", errors.New("同传角色或冻结目标无效")
	}
	if !executorBootLock.TryLock() {
		return "", errors.New("本机正在处理启动或同传请求")
	}
	defer executorBootLock.Unlock()
	entries, err := adapter.run.scan(ctx, "")
	if err != nil {
		return "", errors.New("无法核实已安装环境和本机系统来源")
	}
	var source executorEntry
	for _, entry := range entries {
		if entry.ID == target.InstanceID {
			source = entry
			break
		}
	}
	if source.blocked != "" || source.Mode != target.Mode || source.Revision != target.Revision {
		return "", errors.New("本机系统不可用或版本、模式已改变")
	}
	request := lancontrol.Request{Verb: "enter", Role: role}
	switch source.source {
	case "desktop":
		if source.Mode != "restore" {
			return "", errors.New("请先处理不还原模式下的系统盘更改，再进入同传")
		}
	case "pool-p3":
		request.LinuxInstance = target.InstanceID
	default:
		return "", errors.New("仅支持工厂 Windows 主桌面或已有的 Linux P3 实例")
	}
	idle, err := adapter.command(ctx, lancontrol.Request{Verb: "status"})
	if err != nil {
		return "", err
	}
	if !lanOff(idle) {
		return "", errors.New("已有同传会话或状态异常，请在本机核对")
	}
	if len(idle.Interfaces) != 1 {
		return "", errors.New("无法唯一确定同传网卡，请在本机选择")
	}
	nic := idle.Interfaces[0]
	ip, err := netip.ParseAddr(nic.IP)
	if err != nil || !ip.Is4() || !ip.IsPrivate() {
		return "", errors.New("同传仅允许私网 IPv4 网卡")
	}
	request.Interface = nic.Name
	items, err := adapter.inventory(ctx)
	if err != nil || !lanMatches(items, source.OS, target) {
		return "", errors.New("同传实例、模式、修订或映像指纹无法核实")
	}
	entered, err := adapter.command(ctx, request)
	if err != nil {
		return "", err
	}
	if !lanSession(entered, request, target.Revision) {
		return "", ErrLANUncertain
	}
	state, err := adapter.command(ctx, lancontrol.Request{Verb: "status"})
	if err != nil || !lanSession(state, request, target.Revision) || state.Fingerprint != entered.Fingerprint || entered.Phase == "ready" && state.Phase != "ready" {
		return "", ErrLANUncertain
	}
	message, err := lanSummary(state)
	if err != nil {
		return "", ErrLANUncertain
	}
	return message, nil
}

func lanOff(state lancontrol.Snapshot) bool {
	return state.Role == "off" && state.Phase == "idle" && state.LinuxInstance == "" && !state.WindowsFirstInstall && state.Fingerprint == "" &&
		state.Revision == 0 && state.Completed == 0 && state.Total == 0 && state.Rate == 0 && state.Retries == 0 && state.Resumed == 0 && state.Forwarded == 0 &&
		state.Interfaces != nil && state.Peers != nil && state.Offers != nil && len(state.Peers)+len(state.Offers) == 0
}

func lanMatches(items []fleet.System, osType string, target fleet.Payload) bool {
	found := false
	for _, item := range items {
		if item.ID != target.InstanceID {
			continue
		}
		if found || item.OS != osType || item.BlockedReason != "" || item.Mode != target.Mode || item.Revision != target.Revision || item.LineageID != target.LineageID || !strings.EqualFold(item.V0SHA256, target.V0SHA256) || !strings.EqualFold(item.ContentSHA256, target.ContentSHA256) {
			return false
		}
		if fleet.CompareImage(item, fleet.Terminal{Systems: []fleet.System{item}}).State != "current" {
			return false
		}
		found = true
	}
	return found
}

func lanSession(state lancontrol.Snapshot, request lancontrol.Request, revision string) bool {
	if state.Role != request.Role || state.WindowsFirstInstall || state.LinuxInstance != request.LinuxInstance || !fleet.ValidDigest(state.Fingerprint) || state.Completed != 0 || state.Total != 0 {
		return false
	}
	if state.Phase == "inspecting" {
		return state.Revision == 0
	}
	return state.Phase == "ready" && (state.Revision == 0 && revision == "V0" || state.Revision > 0 && revision == fmt.Sprintf("V1 r%d", state.Revision))
}

func (adapter lanAdapter) command(ctx context.Context, request lancontrol.Request) (lancontrol.Snapshot, error) {
	var empty lancontrol.Snapshot
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	data, err := json.Marshal(request)
	if err != nil || request.Verb != "enter" && request.Verb != "status" {
		return empty, errors.New("不支持的同传请求")
	}
	if _, err = lancontrol.Parse(request.Verb, bytes.NewReader(data)); err != nil {
		return empty, errors.New("同传参数未通过本机校验")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := adapter.run(ctx, []string{"desktop-lan", request.Verb}, data)
	var reply struct {
		Protocol int
		OK       bool
		Command  string
		Result   lancontrol.Snapshot
	}
	if err != nil || ctx.Err() != nil || len(output) > 2<<20 || nativegate.StrictJSON(output, &reply) != nil || reply.Protocol != 1 || !reply.OK || reply.Command != "desktop-lan" {
		if request.Verb == "enter" {
			return empty, ErrLANUncertain
		}
		return empty, errors.New("无法核实同传运行时状态")
	}
	return reply.Result, nil
}

func (adapter lanAdapter) status(ctx context.Context) (string, error) {
	var host struct{ Environment string }
	if err := adapter.run.call(ctx, "status", "", "", &host); err != nil || host.Environment != "installed" {
		return "", errors.New("无法核实已安装的 CloudOS 环境")
	}
	state, err := adapter.command(ctx, lancontrol.Request{Verb: "status"})
	if err != nil {
		return "", err
	}
	return lanSummary(state)
}

func lanSummary(state lancontrol.Snapshot) (string, error) {
	if lanOff(state) {
		return lanIdleSummary, nil
	}
	roles := map[string]string{"sender": "发送端", "receiver": "接收端"}
	phases := map[string]string{"inspecting": "正在核验本机映像", "inspection-failed": "核验失败", "ready": "准备就绪，等待本机操作", "preparing": "准备中", "pairing": "等待配对", "registering": "登记中", "indexing": "索引中", "sending": "发送中", "receiving": "接收中", "verifying": "校验中", "installing": "安装中", "done": "本机任务结束", "failed": "任务失败", "cancelled": "已取消"}
	role, phase := roles[state.Role], phases[state.Phase]
	if role == "" || phase == "" || state.Completed < 0 || state.Total < state.Completed {
		return "", errors.New("同传状态无效")
	}
	message := role + " · " + phase
	if state.Total > 0 {
		message += fmt.Sprintf(" %d%%", int(100*float64(state.Completed)/float64(state.Total)))
	}
	return message, nil
}

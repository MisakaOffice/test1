package cloudfleet

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/nativegate"
	"clouddesktop/shared/fleet"
)

func (agent *service) localTransfer(ctx context.Context) string {
	if agent.lanStatus == nil {
		return "无法核实同传状态"
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	message, err := agent.lanStatus(probe)
	if err != nil || probe.Err() != nil || message == "" {
		return "无法核实同传状态"
	}
	return message
}

func (agent *service) transferState(ctx context.Context, caps []string) (string, []string) {
	if !agent.cfg.AllowLAN {
		return "", caps
	}
	message := agent.localTransfer(ctx)
	if message == lanIdleSummary {
		return message, append(caps, "lan_prepare")
	}
	return message, slices.DeleteFunc(caps, func(kind string) bool { return kind != "cancel_shutdown" })
}

func (agent *service) enterTransfer(ctx context.Context, job task, systems []fleet.System) progress {
	if !agent.cfg.AllowLAN || agent.prepareLAN == nil {
		return failure("本机未允许同传准备")
	}
	var target fleet.Payload
	if nativegate.StrictJSON([]byte(job.Payload), &target) != nil || !validText(target.Alias, 128) || target.LineageID == "" || !fleet.ValidDigest(target.V0SHA256) || !fleet.ValidDigest(target.ContentSHA256) || target.Message != "" || target.DelaySeconds != 0 || !matchesSystem(systems, target) {
		return failure("同传目标已变化或指纹不完整")
	}
	request, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	message, err := agent.prepareLAN(request, strings.TrimPrefix(job.Type, "lan_"), target)
	if errors.Is(err, ErrLANUncertain) || request.Err() != nil {
		return progress{Status: "uncertain", Message: ErrLANUncertain.Error()}
	}
	if err != nil {
		return failure(err.Error())
	}
	return progress{Status: "success", Progress: 100, Message: "同传角色已准备，未自动接收或安装：" + message}
}

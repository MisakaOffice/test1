package cloudfleet

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/nativegate"
	"clouddesktop/shared/fleet"
)

func failure(message string) progress { return progress{Status: "failed", Message: message} }

func powerArgs(kind string, delay int) []string {
	if kind == "cancel_shutdown" && delay == 0 {
		return []string{"-c"}
	}
	if delay < 60 || delay > 3600 || delay%60 != 0 {
		return nil
	}
	switch kind {
	case "shutdown":
		return []string{"-P", "+" + strconv.Itoa(delay/60)}
	case "reboot":
		return []string{"-r", "+" + strconv.Itoa(delay/60)}
	default:
		return nil
	}
}

func (agent *service) process(ctx context.Context, jobs []task, systems []fleet.System) error {
	slices.SortStableFunc(jobs, func(left, right task) int { return cmp.Compare(left.ID, right.ID) })
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if job.ID <= 0 || job.TerminalID != agent.state.TerminalID || job.TerminalID <= 0 {
			continue
		}
		next := agent.state
		if job.Type == "boot_system" {
			if job.ID <= next.LastBoot {
				continue
			}
			next.LastBoot = job.ID
		} else {
			if job.ID <= next.Last {
				continue
			}
			next.Last = job.ID
		}
		next.Pending = append(slices.Clone(next.Pending), receipt{job.ID, progress{Status: "uncertain", Message: "执行中断，结果未知，请在本机核对，未重试"}})
		if err := agent.commit(next); err != nil {
			return err
		}
		result := agent.execute(ctx, job, systems)
		if job.Type == "boot_system" && ctx.Err() != nil {
			return ctx.Err()
		}
		next.Pending = slices.Clone(next.Pending)
		next.Pending[len(next.Pending)-1].Result = result
		if err := agent.commit(next); err != nil {
			return err
		}
	}
	return nil
}

func (agent *service) execute(ctx context.Context, job task, systems []fleet.System) progress {
	if !strings.HasPrefix(strings.TrimSpace(job.Payload), "{") {
		return failure("任务参数无效")
	}
	if job.Type == "boot_system" || job.Type == "shutdown" || job.Type == "reboot" {
		if agent.localTransfer(ctx) != lanIdleSummary {
			return failure("同传未退出或状态未明，不执行电源或启动操作")
		}
	}
	switch job.Type {
	case "lan_sender", "lan_receiver":
		return agent.enterTransfer(ctx, job, systems)
	case "shutdown", "reboot", "cancel_shutdown":
		if !agent.cfg.AllowPower {
			return failure("本机未允许电源操作")
		}
		var payload struct {
			Delay int `json:"delay_seconds"`
		}
		if nativegate.StrictJSON([]byte(job.Payload), &payload) != nil {
			return failure("电源参数无效")
		}
		fast := job.Type != "cancel_shutdown" && payload.Delay == fleet.FastPowerSeconds
		if !fast && powerArgs(job.Type, payload.Delay) == nil {
			return failure("电源操作只支持快速执行或 1 至 60 整分钟，取消任务不设延时")
		}
		request, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if err := agent.power(request, job.Type, payload.Delay); err != nil {
			if request.Err() != nil {
				return progress{Status: "uncertain", Message: "电源请求中断，结果未知，请在本机核对"}
			}
			return failure("系统未接受电源操作")
		}
		if job.Type == "cancel_shutdown" {
			return progress{Status: "success", Progress: 100, Message: "系统已接受取消请求"}
		}
		return progress{Status: "scheduled", Message: "已安排电源操作，未核实完成"}
	case "boot_system":
		if !agent.cfg.AllowBoot {
			return failure("本机未允许切换系统")
		}
		var target fleet.Payload
		if nativegate.StrictJSON([]byte(job.Payload), &target) != nil || target.InstanceID == "" || target.Revision == "" || target.Mode != "restore" && target.Mode != "persist" || target.DelaySeconds != 0 || target.Message != "" {
			return failure("启动参数无效")
		}
		if !matchesSystem(systems, target) {
			return failure("本机目标实例缺失、重复、被阻塞或别名、模式、修订、映像指纹不符")
		}
		if err := agent.boot(ctx, target); err != nil {
			if errors.Is(err, ErrBootUncertain) {
				return progress{Status: "uncertain", Message: ErrBootUncertain.Error()}
			}
			if validText(err.Error(), 1024) {
				return failure(err.Error())
			}
			return failure("本机启动预检或提交失败")
		}
		return progress{Status: "scheduled", Message: "已提交启动请求，等待目标实例上线核实"}
	default:
		return failure("CloudOS 不支持该指令")
	}
}

func matchesSystem(systems []fleet.System, target fleet.Payload) bool {
	found := false
	for _, item := range systems {
		if item.ID != target.InstanceID {
			if target.Alias != "" && strings.EqualFold(item.Alias, target.Alias) {
				return false
			}
			continue
		}
		if found || target.Alias != "" && target.Alias != item.Alias || target.Mode != item.Mode || target.Revision != item.Revision || !matchesImage(item, target) {
			return false
		}
		found = true
	}
	return found
}

func matchesImage(item fleet.System, target fleet.Payload) bool {
	return item.BlockedReason == "" && (target.LineageID == "" || target.LineageID == item.LineageID) &&
		(target.V0SHA256 == "" || fleet.ValidDigest(target.V0SHA256) && strings.EqualFold(target.V0SHA256, item.V0SHA256)) &&
		(target.ContentSHA256 == "" || fleet.ValidDigest(target.ContentSHA256) && strings.EqualFold(target.ContentSHA256, item.ContentSHA256))
}

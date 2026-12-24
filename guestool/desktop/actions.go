package main

import (
	"cmp"
	"fmt"
	"runtime"
	"strings"

	"clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

var taskTitles = map[string]string{
	"assist": "远程协助", "notify": "管理通知", "shutdown": "计划关机", "reboot": "计划重启", "cancel_shutdown": "取消关机或重启",
}

var taskStates = map[string]string{
	"scheduled": "系统已安排，尚未验证执行结果",
	"running":   "处理中", "opened": "本机工具已打开", "rejected": "已拒绝", "ended": "已结束", "success": "已完成", "failed": "失败", "pending": "等待中",
}

func active(task fleet.Task) bool {
	return task.Type == "assist" && (task.Status == "running" || task.Status == "opened")
}

func (state *desktop) pending() int {
	count := 0
	for _, task := range state.snapshot.Tasks {
		if active(task) {
			count++
		}
	}
	return count
}

func (state *desktop) latestNotice() string {
	for _, task := range state.snapshot.Tasks {
		if task.Type == "notify" && task.Status == "success" {
			return task.Payload.Message
		}
	}
	return "暂无管理通知"
}

func taskLabel(task fleet.Task) string {
	if task.Type == "assist" && task.Status == "running" {
		return "等待你的确认"
	}
	return cmp.Or(taskStates[task.Status], task.Status)
}

func (state *desktop) tasks(ctx *ui.Context) {
	assist := state.page == "远程协助"
	if assist {
		desktopui.Card(ctx).Children(func() {
			heading(ctx, when(state.available, "有人值守的远程协助", "未检测到本机协助工具"))
			ui.Text(ctx, "接受只会打开本机工具，不会建立远程连接。请先核实请求来源。")
			desktopui.Muted(ctx, state.guidance)
		})
	}
	count := 0
	for _, task := range state.snapshot.Tasks {
		if assist && !active(task) || state.page == "通知中心" && (task.Type != "notify" || task.Status != "success") {
			continue
		}
		count++
		desktopui.Card(ctx.Key(task.ID)).Children(func() {
			label := taskLabel(task)
			ui.Row(ctx).Gap(10).Children(func() {
				heading(ctx, fmt.Sprintf("%s  #%d", cmp.Or(taskTitles[task.Type], task.Type), task.ID))
				desktopui.Muted(ctx, date(task.UpdatedAt))
				ui.Spacer(ctx)
				color := ctx.Theme().Accent
				if task.Status == "failed" {
					color = ctx.Theme().Danger
				}
				ui.Text(ctx, label).TextColor(color).FontSize(13)
			})
			if task.Payload.Message != "" {
				ui.Text(ctx, task.Payload.Message).Selectable()
			}
			if assist {
				state.consent(ctx, task)
			} else if state.page == "任务记录" {
				if task.Message != "" && task.Message != task.Payload.Message {
					desktopui.Muted(ctx, task.Message).Selectable()
				}
				if task.Payload.DelaySeconds > 0 {
					desktopui.Muted(ctx, fmt.Sprintf("延迟 %d 秒", task.Payload.DelaySeconds))
				}
				if task.Progress > 0 && task.Progress < 100 {
					ui.Progress(ctx, float64(task.Progress)/100).Label("任务进度")
				}
			}
		})
	}
	if count == 0 {
		desktopui.Card(ctx).Padding(24).Children(func() {
			desktopui.Muted(ctx, map[string]string{"远程协助": "暂无待处理的协助请求", "通知中心": "暂无管理通知", "任务记录": "尚无任务记录"}[state.page])
		})
	}
}

func (state *desktop) consent(ctx *ui.Context, task fleet.Task) {
	disabled := !state.connected() || state.busy || task.ID <= 0
	if task.Status == "opened" {
		ui.Text(ctx, "请先在系统协助工具中断开连接。此处结束协助仅向服务报告结束，不能停止屏幕共享。").TextColor(ctx.Theme().Warning)
		if desktopui.Button(ctx.Key("end"), "结束协助").AlignSelf(ui.Start).Disabled(disabled).Clicked() {
			state.answer(task.ID, "end")
		}
		return
	}
	ui.Row(ctx).Gap(10).Children(func() {
		if desktopui.Button(ctx.Key("reject"), "拒绝").Disabled(disabled).Clicked() {
			state.answer(task.ID, "reject")
		}
		if desktopui.Primary(ctx.Key("accept"), "接受并打开工具").Disabled(disabled || !state.available).Clicked() {
			state.answer(task.ID, "accept")
		}
	})
}

func (state *desktop) settings(ctx *ui.Context) {
	desktopui.Card(ctx).Gap(12).Children(func() {
		heading(ctx, "管理服务配置")
		desktopui.Muted(ctx, state.connectionLabel()+"　·　保存需要本机管理员权限。")
		input := func(label string, value *string, secret bool) {
			ui.Row(ctx).Gap(12).Children(func() {
				desktopui.Muted(ctx, label+"：").Width(92)
				key := label
				if secret {
					key += fmt.Sprint(state.secretKey)
				}
				field := ui.TextInput(ctx.Key(key), value).Label(label).Grow(1).Height(36).Disabled(state.busy)
				if secret {
					field.Password().Placeholder("仅首次注册或换服务器时填写，已绑定请留空")
				}
				if field.Changed() {
					state.dirty = true
				}
			})
		}
		input("终端名称", &state.draft.Name, false)
		if ui.Checkbox(ctx, &state.draft.AllowPower, "允许管理端下发关机和重启任务").Disabled(state.busy).Changed() {
			state.dirty = true
		}
		desktopui.Muted(ctx, "仅对可信的管理服务器开启此权限。远程协助始终需要本人确认。")
		if desktopui.Button(ctx.Key("advanced"), when(state.advanced, "收起高级设置", "高级设置")).AlignSelf(ui.Start).Disabled(state.busy).Clicked() {
			if state.advanced {
				state.hideAdvanced()
			} else {
				state.advanced = true
			}
		}
		if state.advanced {
			desktopui.Muted(ctx, "手动接入或换绑时填写 HTTPS 地址和新令牌。仅本机回环可使用 HTTP。")
			input("服务器地址", &state.draft.ServerURL, false)
			input("注册令牌", &state.draft.EnrollmentToken, true)
		}
		ui.Row(ctx).Gap(10).Children(func() {
			ui.Spacer(ctx)
			if desktopui.Button(ctx, "放弃更改").Disabled(state.busy || !state.dirty).Clicked() {
				state.secretKey++
				state.resetDraft()
			}
			if desktopui.Primary(ctx, "保存设置").Disabled(state.busy || !state.connected() || !state.dirty).Clicked() {
				settings := state.draft
				settings.ServerURL = strings.TrimSpace(settings.ServerURL)
				settings.Name = strings.TrimSpace(settings.Name)
				settings.EnrollmentToken = strings.TrimSpace(settings.EnrollmentToken)
				state.draft.EnrollmentToken = ""
				state.secretKey++
				state.save(settings)
			}
		})
	})
}

func (state *desktop) diagnostics(ctx *ui.Context) {
	fields(ctx, "诊断结果", [2]string{"本地服务", when(state.connected(), "通信正常", "未连接")},
		[2]string{"管理服务器", state.connectionLabel()}, [2]string{"上次同步", date(state.updated)},
		[2]string{"代理版本", state.snapshot.Terminal.Inventory.AgentVersion}, [2]string{"协助工具", when(state.available, "可用", "未检测到")},
		[2]string{"系统托盘", when(state.tray, "已启用", "不可用")}, [2]string{"最近错误", state.snapshot.LastError})
	desktopui.Card(ctx).Children(func() {
		heading(ctx, "排查建议")
		desktopui.Muted(ctx, when(runtime.GOOS == "windows", "在 Windows 服务中确认 Guestool 代理已启动，并检查本机服务访问权限。", "检查 guestool-linux 服务是否运行，并确认当前用户有 guestool 组访问权限。"))
		desktopui.Muted(ctx, "新设备需由管理员在管理端批准。若长期离线，请检查网络和系统时间。")
		if desktopui.Button(ctx, "查看运行日志").AlignSelf(ui.Start).Clicked() {
			state.page = "运行日志"
		}
	})
}

func (state *desktop) logs(ctx *ui.Context) {
	ui.SearchField(ctx, &state.query).Placeholder("筛选日志内容").Label("筛选日志")
	desktopui.Card(ctx).Gap(14).Children(func() {
		found := false
		query := strings.ToLower(strings.TrimSpace(state.query))
		for _, line := range state.snapshot.Logs {
			if strings.Contains(strings.ToLower(line), query) {
				ui.Text(ctx, line).FontSize(13).Selectable()
				found = true
			}
		}
		if !found {
			desktopui.Muted(ctx, when(query == "", "暂无服务日志", "没有匹配的日志"))
		}
	})
}

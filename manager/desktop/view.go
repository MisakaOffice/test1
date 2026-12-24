package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

var (
	consoleAccent   = ui.Hex("#1D70F2")
	consoleAccentBg = ui.Hex("#E8F1FF")
	consoleBg       = ui.Hex("#F3F5F7")
	consoleBorder   = ui.Hex("#E5E8EE")
	consoleText     = ui.Hex("#1C1D1E")
	consoleMuted    = ui.Hex("#7F838A")
	consoleGreen    = ui.Hex("#17AF80")
	consoleAmber    = ui.Hex("#E59A1A")
	consoleRed      = ui.Hex("#E5484D")
)

func applyConsoleTheme(ctx *ui.Context) *ui.Theme {
	theme := kit.Apply(ctx)
	theme.Accent = consoleAccent
	theme.AccentHover = ui.Hex("#1258C9")
	theme.AccentPressed = ui.Hex("#0F4BA6")
	theme.InactiveAccent = consoleAccent
	theme.Background = ui.Hex("#FFFFFF")
	theme.Surface = ui.Hex("#FFFFFF")
	theme.SurfaceHover = ui.Hex("#F2F7FF")
	theme.SurfacePressed = consoleAccentBg
	theme.Border = ui.Hex("#DDE1E7")
	theme.Text = consoleText
	theme.TextMuted = consoleMuted
	theme.Success = consoleGreen
	theme.Warning = ui.Hex("#C47B00")
	theme.Danger = consoleRed
	theme.Focus = consoleAccent
	theme.Radius = 4
	theme.Spacing = 4
	theme.FontSize = 13
	theme.Scrollbar = ui.RGBA(0, 0, 0, 0.18)
	ctx.SetTheme(theme)
	return theme
}

func consolePanel(ctx *ui.Context) ui.Element {
	theme := ctx.Theme()
	return ui.Column(ctx).Background(theme.Surface).Border(1, consoleBorder).Radius(4).
		Shadow(0, 1, 4, 0, ui.RGBA(28, 29, 30, 0.06))
}

func consoleCard(ctx *ui.Context) ui.Element {
	return consolePanel(ctx).Padding(14).Gap(10)
}

func (app *desktop) view(ctx *ui.Context) {
	theme := applyConsoleTheme(ctx)
	app.poll(ctx)
	app.network.poll(ctx)
	width, _ := ctx.Size()
	ui.Column(ctx).Fill().Background(consoleBg).Children(func() {
		ui.Row(ctx).FillWidth().Height(48).PaddingX(18).Gap(6).AlignItems(ui.Center).Background(theme.Surface).BorderWidth(0, 0, 1, 0).BorderColor(consoleBorder).Children(func() {
			ui.Column(ctx).Size(30, 30).Radius(6).Background(consoleAccentBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Icon(ctx, toolIcons["cluster"]).FontSize(18).TextColor(theme.Accent)
			})
			ui.Text(ctx, "云桌面控制台").Bold().FontSize(16).TextColor(consoleText)
			if width >= 1160 {
				kit.Muted(ctx, "CloudOS 管理端").PaddingX(2).FontSize(11)
			}
			ui.Spacer(ctx)
			for _, page := range []string{"终端管理", "映像管理", "集群概览", "任务中心", "操作审计", "连接设置"} {
				active := app.page == page
				button := ui.ButtonBase(ctx.Key(page)).Label(page).Height(46).PaddingX(9).Gap(5).Radius(0).
					BorderWidth(0, 0, 2, 0).BorderColor(ui.Color{}).Cursor(ui.CursorPointer)
				if active {
					button.BorderColor(theme.Accent)
				}
				if button.Hovered() && !active {
					button.Background(ui.Hex("#F7F9FC"))
				}
				button.Children(func() {
					if width >= 1180 {
						tint := consoleMuted
						if active {
							tint = theme.Accent
						}
						ui.Icon(ctx, pageIcons[page]).FontSize(14).TextColor(tint)
					}
					text := ui.Text(ctx, page).FontSize(13).TextColor(ui.Hex("#5D6470"))
					if active {
						text.TextColor(theme.Accent).Bold()
					}
				})
				if button.Clicked() {
					if page != "连接设置" {
						app.advanced, app.token = false, ""
					}
					app.page = page
					app.historyQuery = ""
					app.detail = false
					app.hint = ""
				}
			}
			ui.Box(ctx).Size(1, 18).Background(ui.Hex("#E6E9EF")).MarginX(4)
			if app.network.server != nil {
				pill := ui.ButtonBase(ctx.Key("pxe-running")).Label("PXE 运行中").Height(24).PaddingX(7).Radius(3).
					Background(ui.Hex("#EAF8F3")).Gap(5).Cursor(ui.CursorPointer)
				pill.Children(func() {
					ui.Box(ctx).Size(6, 6).Radius(3).Background(theme.Success)
					ui.Text(ctx, "PXE 运行中").FontSize(12).TextColor(ui.Hex("#11865F"))
				})
				if pill.Clicked() {
					app.network.show("deploy")
				}
			}
			if app.page != "终端管理" {
				refresh := ui.ButtonBase(ctx.Key("refresh")).Label("刷新").Size(28, 28).Radius(4).Tooltip("刷新数据").Disabled(app.busy || app.client == nil).Cursor(ui.CursorPointer)
				if refresh.Hovered() && !app.busy && app.client != nil {
					refresh.Background(ui.Hex("#F2F7FF"))
				}
				refresh.Children(func() {
					ui.Icon(ctx, toolIcons["refresh"]).FontSize(15).TextColor(consoleMuted)
				})
				if refresh.Clicked() {
					app.refresh(ctx, nil)
				}
			}
			state, color := "未连接", theme.TextMuted
			if app.client != nil {
				state, color = "远程服务", theme.Success
				if app.local {
					state = "独立服务"
				}
			}
			if app.syncError != "" {
				state, color = "同步异常", theme.Danger
			}
			if app.busy {
				state, color = "处理中…", theme.Accent
			}
			if kit.Button(ctx.Key("open-about"), "关于").Height(28).PaddingX(10).Clicked() {
				app.showAbout, app.aboutError = true, ""
			}
			ui.Box(ctx).Size(7, 7).Radius(4).Background(color)
			ui.Text(ctx, state).FontSize(12).TextColor(theme.TextMuted)
		})
		ui.Column(ctx.Key(app.page+"-content")).Grow(1).MinHeight(0).Padding(12, 10).Gap(8).Children(func() {
			if app.client == nil && app.retry != nil && app.connectionError != "" && !app.advanced {
				ui.Row(ctx).AlignItems(ui.Center).Gap(10).Children(func() {
					ui.Text(ctx, "暂时无法连接管理服务，将自动重试。").TextColor(theme.Warning)
					if kit.Button(ctx, "立即重试").Height(28).Disabled(app.busy).Clicked() {
						app.next = time.Now()
						ctx.Invalidate()
					}
				})
			}
			for _, line := range []string{app.problem, app.syncError, app.notice} {
				if line == "" {
					continue
				}
				color := theme.Danger
				if line == app.notice {
					color = theme.Success
				}
				ui.Row(ctx).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(ctx, line).Grow(1).MaxLines(2).TextColor(color).Tooltip(line)
					if line != app.syncError && kit.Button(ctx.Key("dismiss"), "知道了").Clicked() {
						app.notice, app.problem = "", ""
					}
				})
			}
			if app.hint != "" {
				ui.Row(ctx).FillWidth().Height(34).PaddingX(10).AlignItems(ui.Center).Gap(8).Radius(4).
					Background(ui.Hex("#FFF8E8")).Border(1, ui.Hex("#FFE2AE")).Children(func() {
					ui.Box(ctx).Size(6, 6).Radius(3).Background(consoleAmber)
					ui.Text(ctx, app.hint).Grow(1).FontSize(13).TextColor(ui.Hex("#8A5600")).SingleLine().Tooltip(app.hint)
					if ui.Button(ctx, "关闭提示").Height(24).PaddingX(8).FontSize(12).TextColor(ui.Hex("#8A5600")).
						BorderWidth(0).Background(ui.Color{}).Clicked() {
						app.hint = ""
						ctx.Invalidate()
					}
				})
			}
			switch app.page {
			case "集群概览":
				app.overview(ctx)
			case "终端管理":
				app.terminals(ctx, width)
			case "映像管理":
				app.imagePage(ctx, width)
			case "连接设置":
				app.settings(ctx)
			default:
				app.records(ctx)
			}
		})
	})
	app.dialog(ctx)
	app.lanDialog(ctx)
	app.network.dialog(ctx, app)
	app.aboutDialog(ctx)
}

func stamp(when time.Time) string {
	if when.IsZero() {
		return "暂无记录"
	}
	return when.Local().Format("01-02 15:04:05")
}

func (app *desktop) overview(ctx *ui.Context) {
	theme := ctx.Theme()
	online, active := 0, 0
	groups := make(map[string]int)
	var cpu, memory, disk float64
	for _, terminal := range app.data.Terminals {
		groups[groupName(terminal.Group)]++
		if terminal.Online {
			online++
			cpu += terminal.Metrics.CPUPercent
			memory += terminal.Metrics.MemoryPercent
			disk += terminal.Metrics.DiskPercent
		}
	}
	for _, task := range app.data.Tasks {
		if activeTask(task.Status) {
			active++
		}
	}
	ui.Scroll(ctx).Grow(1).Gap(16).Children(func() {
		ui.Row(ctx).AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Text(ctx, "集群概览").Bold().FontSize(24)
			kit.Muted(ctx, "最近同步  "+stamp(app.synced))
			ui.Spacer(ctx)
			if kit.Primary(ctx, "管理终端").Clicked() {
				app.page = "终端管理"
			}
		})
		ui.Row(ctx).Gap(12).Children(func() {
			for _, item := range []struct {
				label string
				count int
				color ui.Color
			}{{"终端总数", len(app.data.Terminals), theme.Accent}, {"在线终端", online, theme.Success}, {"离线终端", len(app.data.Terminals) - online, theme.Warning}, {"待处理 / 执行中", active, theme.Text}} {
				consoleCard(ctx).Grow(1).Children(func() {
					kit.Muted(ctx, item.label)
					ui.Textf(ctx, "%d", item.count).Bold().FontSize(30).TextColor(item.color)
				})
			}
		})
		ui.Row(ctx).Gap(12).AlignItems(ui.Stretch).Children(func() {
			consoleCard(ctx).Grow(1).Children(func() {
				kit.Title(ctx, "在线终端平均负载")
				if online == 0 {
					kit.Muted(ctx, "暂无在线终端，等待心跳上报")
					return
				}
				count := float64(online)
				meter(ctx, "CPU", cpu/count)
				meter(ctx, "内存", memory/count)
				meter(ctx, "磁盘", disk/count)
			})
			consoleCard(ctx).Grow(1).Children(func() {
				kit.Title(ctx, fmt.Sprintf("终端分布 · %d 个分组", len(groups)))
				if len(groups) == 0 {
					kit.Muted(ctx, "请在终端管理中查看自动发现的待接入设备。")
				}
				for _, group := range sortedGroups(app.data.Terminals) {
					ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
						if kit.Button(ctx.Key(group), group).Grow(1).Clicked() {
							app.filter = filter{group: group, status: "全部状态"}
							clear(app.selected)
							app.page = "终端管理"
						}
						ui.Textf(ctx, "%d 台", groups[group])
					})
				}
			})
		})
		consoleCard(ctx).Children(func() {
			kit.Title(ctx, "最近任务")
			if len(app.data.Tasks) == 0 {
				kit.Muted(ctx, "暂无任务。选择终端并提交操作后，在这里查看进度。")
			}
			for _, task := range app.data.Tasks[:min(5, len(app.data.Tasks))] {
				app.taskLine(ctx, task)
			}
		})
	})
}

func (app *desktop) settings(ctx *ui.Context) {
	ui.Scroll(ctx).Grow(1).Gap(14).Children(func() {
		kit.Title(ctx, "连接设置")
		kit.Muted(ctx, "管理服务会自动发现请求接入的设备。请在终端管理中核对设备信息并选择接入。")
		if kit.Button(ctx, "高级设置").AlignSelf(ui.Start).Clicked() {
			app.advanced = !app.advanced
			if !app.advanced {
				app.token = ""
			}
			ctx.Invalidate()
		}
		if !app.advanced {
			return
		}
		if app.connectionError != "" {
			ui.Text(ctx, app.connectionError).TextColor(ctx.Theme().Danger).MaxLines(3).Tooltip(app.connectionError)
		}
		if app.client != nil {
			ui.Text(ctx, "当前服务  ·  "+app.endpoint)
		}
		consoleCard(ctx).Children(func() {
			kit.Title(ctx, "远程管理")
			kit.Muted(ctx, "仅在手动连接远程管理服务时填写。管理令牌可下发命令，查看令牌仅供只读访问。令牌不保存到磁盘。")
			ui.TextInput(ctx.Key("url"), &app.address).Label("服务地址").Placeholder("https://cluster.example.com:9843").Height(36)
			ui.TextInput(ctx.Key("secret"), &app.token).Label("访问令牌").Password().Placeholder("访问令牌").Height(36)
			if kit.Primary(ctx, "验证并连接").AlignSelf(ui.Start).Disabled(app.busy).Clicked() {
				app.connect(ctx, false)
			}
		})
		consoleCard(ctx).Children(func() {
			kit.Title(ctx, "独立模式")
			kit.Muted(ctx, "本机管理接口与局域网接入分离。普通终端无需手动配置；跨网段远程管理才需要单独配置 HTTPS。")
			ui.Text(ctx, filepath.Join(app.dir, "cluster.json")).Bold()
			kit.Muted(ctx, "配置文件包含管理凭据，请勿分发。普通终端可在「终端管理 → 待接入」中审核接入。")
			ui.Row(ctx).Gap(8).Children(func() {
				if kit.Primary(ctx, "启动独立服务").Disabled(app.busy || app.local).Clicked() {
					app.connect(ctx, true)
				}
				if kit.Button(ctx, "打开配置目录").Clicked() {
					if err := mygo.Shell.OpenPath(app.dir); err != nil {
						app.problem = err.Error()
					}
				}
			})
		})
	})
}

var stageLabels = map[string]string{
	"unverified": "未证实 · 已人工核对",
	"pending":    "待执行", "queued": "排队中", "running": "执行中", "success": "成功", "failed": "失败",
	"cancelled": "已取消", "opened": "工具已开", "ended": "已结束", "rejected": "已拒绝", "sent": "已发送",
	"scheduled": "已安排", "expired": "已过期", "sending": "发送中", "waiting_cloudos": "等待 CloudOS",
	"waiting_guest": "等待目标实例", "blocked": "已阻止", "uncertain": "结果待核对", "verified": "已验收", "skipped": "已跳过",
}

func taskStage(task fleet.Task) string {
	if task.Status == "scheduled" && (task.Type == "reboot" || task.Type == "shutdown") {
		return "已安排 " + task.UpdatedAt.Local().Add(time.Duration(task.Payload.DelaySeconds)*time.Second).Format("15:04:05")
	}
	if switching(task.Type) && task.Status == "success" {
		return "已提交，未验收"
	}
	if label := stageLabels[task.Status]; label != "" {
		return label
	}
	return task.Status
}

func (app *desktop) taskLine(ctx *ui.Context, task fleet.Task) {
	label := actions[task.Type]
	if label == "" {
		label = task.Type
	}
	status := taskStage(task)
	color := ctx.Theme().Accent
	if task.Status == "failed" || task.Status == "blocked" {
		color = ctx.Theme().Danger
	} else if task.Status == "verified" || task.Status == "success" && !switching(task.Type) {
		color = ctx.Theme().Success
	} else if task.Status == "uncertain" || task.Status == "unverified" {
		color = ctx.Theme().Warning
	}
	ui.Row(ctx).Gap(12).Height(64).AlignItems(ui.Center).Children(func() {
		ui.Column(ctx).Width(158).Gap(4).Children(func() {
			ui.Textf(ctx, "#%d  %s", task.ID, label).SingleLine()
			kit.Muted(ctx, stamp(task.CreatedAt)).FontSize(12)
		})
		ui.Column(ctx).Width(144).Gap(4).Children(func() {
			ui.Textf(ctx, "终端 #%d", task.TerminalID)
			if task.Batch != "" {
				kit.Muted(ctx, "批次 "+task.Batch).FontSize(12).SingleLine().Tooltip(task.Batch).Selectable()
			}
		})
		if !switching(task.Type) && activeTask(task.Status) {
			status += fmt.Sprintf("  %d%%", task.Progress)
		}
		ui.Text(ctx, status).TextColor(color).Width(122)
		message := task.Message
		if message == "" {
			message = task.Payload.Message
		}
		if task.Type == "boot_system" {
			payload := task.Payload
			message = strings.TrimSpace(strings.Join([]string{payload.Alias, payload.InstanceID, payload.Revision, modeName(payload.Mode), message}, " "))
		}
		kit.Muted(ctx, message).Grow(1).MinWidth(0).MaxLines(2).Tooltip(message)
		if action := resolutionAction(task.Status); action != "" && app.page == "任务中心" {
			_, supported := app.client.(resolutionService)
			button := kit.Button(ctx.Key(task.ID), actions[action]).Height(30).PaddingX(9).Disabled(!supported || app.busy || app.syncError != "")
			if button.Clicked() {
				app.form = draft{kind: action, job: task}
				app.confirm, app.validation = true, ""
			}
		}
	})
}

func (app *desktop) records(ctx *ui.Context) {
	tasks := app.page == "任务中心"
	query := strings.ToLower(strings.TrimSpace(app.historyQuery))
	var indices []int
	batches := make(map[string]bool)
	var verified, problems, waiting int
	if tasks {
		for index, task := range app.data.Tasks {
			if query == "" || strings.Contains(strings.ToLower(fmt.Sprint(task, actions[task.Type], taskStage(task))), query) {
				indices = append(indices, index)
				if task.Batch != "" {
					batches[task.Batch] = true
				}
				switch task.Status {
				case "verified":
					verified++
				case "blocked", "uncertain", "failed", "expired":
					problems++
				case "waiting_cloudos", "waiting_guest":
					waiting++
				}
			}
		}
	} else {
		for index, event := range app.data.Audit {
			if query == "" || strings.Contains(strings.ToLower(fmt.Sprint(event)), query) {
				indices = append(indices, index)
			}
		}
	}
	ui.Row(ctx).Gap(12).AlignItems(ui.Center).Children(func() {
		kit.Title(ctx, app.page)
		prompt := "筛选记录"
		if tasks {
			prompt = "筛选批次、终端、阶段或原因"
		}
		if ui.TextInput(ctx, &app.historyQuery).Placeholder(prompt).Width(235).Height(34).Changed() {
			app.history.ScrollTo(0, ui.Start)
		}
		if tasks {
			kit.Muted(ctx, fmt.Sprintf("%d 批次 · 等待交接 %d · 已验收 %d · 需核对 %d", len(batches), waiting, verified, problems)).FontSize(13)
		}
	})
	consoleCard(ctx).Grow(1).Children(func() {
		if len(indices) == 0 {
			kit.Muted(ctx, "暂无匹配记录")
			return
		}
		ui.List(ctx, &app.history, len(indices), func(row int) {
			index := indices[row]
			if tasks {
				app.taskLine(ctx, app.data.Tasks[index])
				return
			}
			event := app.data.Audit[index]
			ui.Row(ctx).Height(56).Gap(12).AlignItems(ui.Center).Children(func() {
				kit.Muted(ctx, stamp(event.At)).Width(120)
				ui.Text(ctx, event.Actor).Width(110).SingleLine().Tooltip(event.Actor)
				ui.Text(ctx, event.Action).Width(150).Bold().SingleLine().Tooltip(event.Action)
				kit.Muted(ctx, event.Detail).Grow(1).MaxLines(2).Tooltip(event.Detail)
			})
		}).Grow(1)
	})
}

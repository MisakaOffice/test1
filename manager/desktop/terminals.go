package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/desktop-ui/assistance"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

func sortedGroups(terminals []fleet.Terminal) []string {
	var groups []string
	for _, terminal := range terminals {
		groups = append(groups, groupName(terminal.Group))
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

func (app *desktop) terminals(ctx *ui.Context, width float32) {
	app.onboardingBar(ctx)
	if app.onboarding.visible {
		app.pendingTable(ctx, width)
		return
	}
	rows := app.filter.match(app.data.Terminals)
	app.ribbon(ctx, width, rows)
	previous := app.filter
	consolePanel(ctx).Padding(10).Gap(6).Children(func() {
		app.searchBar(ctx, width, rows)
	})
	consolePanel(ctx).Grow(1).MinHeight(0).Padding(12).Gap(8).Children(func() {
		if previous != app.filter {
			rows = app.filter.match(app.data.Terminals)
			app.limitSelection(rows)
			app.rows.ScrollTo(0, ui.Start)
			ctx.Invalidate()
		}
		app.deviceTable(ctx, width, rows)
	})
	var focused fleet.Terminal
	for _, terminal := range rows {
		if terminal.ID == app.focus {
			focused = terminal
			break
		}
	}
	if focused.ID > 0 {
		_, height := ctx.Size()
		ui.Modal(ctx, &app.detail, func() {
			dialogWidth := min(560, width-80)
			bodyHeight := float32(min(max(height-260, 220), 520))
			ui.Column(ctx).Width(dialogWidth).Gap(12).Children(func() {
				detailsHeader(ctx, focused)
				ui.Scroll(ctx).Width(dialogWidth).Height(bodyHeight).Gap(10).Children(func() {
					details(ctx, focused)
				})
				ui.Row(ctx).FillWidth().Justify(ui.End).Children(func() {
					if kit.Button(ctx, "关闭").Height(34).PaddingX(16).Clicked() {
						app.detail = false
					}
				})
			})
		})
	} else {
		app.detail = false
	}
}

func meter(ctx *ui.Context, label string, value float64) {
	ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(ctx, label).Width(46)
		bar := ui.Progress(ctx, max(0, min(value/100, 1))).Grow(1).Label(label)
		if value >= 90 {
			bar.TextColor(ctx.Theme().Warning)
		}
		ui.Textf(ctx, "%.1f%%", value).Width(58).TextAlign(ui.End)
	})
}

func detailsHeader(ctx *ui.Context, terminal fleet.Terminal) {
	tone, text := "success", "在线"
	if !terminal.Online {
		tone, text = "neutral", "离线"
	}
	ui.Row(ctx).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Column(ctx).Size(38, 38).Radius(8).Background(consoleAccentBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Icon(ctx, toolIcons["details"]).FontSize(20).TextColor(consoleAccent)
		})
		ui.Column(ctx).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Row(ctx).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(ctx, nameOf(terminal)).Bold().FontSize(17).TextColor(consoleText).Grow(1).MinWidth(0).
					SingleLine().Tooltip(nameOf(terminal))
				dialogBadge(ctx, text, tone)
			})
			meta := fmt.Sprintf("%s · %s · 最近心跳 %s", groupName(terminal.Group), environment(terminal.Inventory.OS), stamp(terminal.LastSeen))
			ui.Text(ctx, meta).FontSize(12).TextColor(consoleMuted).SingleLine().Tooltip(meta)
		})
	})
}

func details(ctx *ui.Context, terminal fleet.Terminal) {
	info, metrics := terminal.Inventory, terminal.Metrics
	if !terminal.Online {
		dialogNotice(ctx, "warn", "终端当前离线，以下为最近一次心跳上报的缓存信息。")
	}
	resource := dialogCard(ctx)
	resource.Children(func() {
		dialogSectionTitle(ctx, "资源使用", "最近心跳")
		meter(ctx, "CPU", metrics.CPUPercent)
		meter(ctx, "内存", metrics.MemoryPercent)
		meter(ctx, "磁盘", metrics.DiskPercent)
		if info.DiskBytes > 0 {
			ui.Textf(ctx, "磁盘可用 %.1f / %.1f GiB", float64(metrics.DiskFreeBytes)/(1<<30), float64(info.DiskBytes)/(1<<30)).
				FontSize(12).TextColor(consoleMuted)
		}
	})
	login := "未登录"
	if metrics.LoggedIn {
		login = "已登录"
	}
	if len(terminal.Systems) > 0 || slices.Contains(terminal.Bindings, cloudBinding) {
		systems := dialogCard(ctx)
		systems.Gap(6)
		systems.Children(func() {
			dialogSectionTitle(ctx, "系统实例", fmt.Sprintf("%d 个", len(terminal.Systems)))
			for _, system := range terminal.Systems {
				bound := slices.Contains(terminal.Bindings, fleet.Binding{OS: system.OS, InstanceID: system.ID})
				state, tone := "未绑定", "neutral"
				if bound {
					state, tone = "已绑定", "success"
				}
				ui.Row(ctx).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Column(ctx).Grow(1).MinWidth(0).Gap(2).Children(func() {
						title := system.Name
						if title == "" {
							title = system.ID
						}
						ui.Text(ctx, title).FontSize(13).Bold().TextColor(consoleText).SingleLine().Tooltip(systemInfo(system))
						ui.Text(ctx, systemInfo(system)).FontSize(12).TextColor(consoleMuted).SingleLine().Tooltip(systemInfo(system))
						if system.BlockedReason != "" {
							ui.Text(ctx, "已阻止："+system.BlockedReason).FontSize(12).TextColor(consoleRed).SingleLine().Tooltip(system.BlockedReason)
						}
					})
					dialogBadge(ctx, state, tone)
				})
			}
			if slices.Contains(terminal.Bindings, cloudBinding) {
				ui.Text(ctx, "CloudOS 已绑定，可由管理端请求返回 CloudOS。").FontSize(12).TextColor(consoleMuted)
			}
		})
	}
	fields := make([][2]string, 0, 14)
	for _, field := range [][2]string{
		{"主机名", info.Hostname}, {"IP 地址", info.IP}, {"MAC 地址", info.MAC}, {"操作系统", osLabel(info)},
		{"处理器", fmt.Sprintf("%s · %d 核", info.CPU, info.Cores)}, {"内存", fmt.Sprintf("%.1f GiB", float64(info.MemoryBytes)/(1<<30))},
		{"显卡", info.GPU}, {"主板", info.Board}, {"分辨率", info.Resolution}, {"客户端", info.AgentVersion}, {"会话", login},
		{"运行时间", fmt.Sprintf("%d 小时 %d 分钟", metrics.UptimeSeconds/3600, metrics.UptimeSeconds%3600/60)},
		{"网络", fmt.Sprintf("收 %d / 发 %d KiB/s", metrics.RXBytesPerSec/1024, metrics.TXBytesPerSec/1024)},
	} {
		if strings.TrimSpace(field[1]) != "" {
			fields = append(fields, field)
		}
	}
	if len(fields) > 0 {
		hardware := dialogCard(ctx)
		hardware.Children(func() {
			dialogSectionTitle(ctx, "设备信息", "来自最近心跳")
			for index := 0; index < len(fields); index += 2 {
				ui.Row(ctx).FillWidth().Gap(12).AlignItems(ui.Start).Children(func() {
					for column := index; column < min(index+2, len(fields)); column++ {
						field := fields[column]
						ui.Column(ctx).Grow(1).Width(0).MinWidth(0).Gap(2).Children(func() {
							ui.Text(ctx, field[0]).FontSize(11).TextColor(consoleMuted).SingleLine()
							ui.Text(ctx, field[1]).FontSize(13).TextColor(consoleText).MaxLines(2).Tooltip(field[1])
						})
					}
				})
			}
		})
	}
}

func osLabel(inventory fleet.Inventory) string {
	version := strings.TrimSpace(inventory.Version)
	name := strings.TrimSpace(inventory.OS)
	switch {
	case version == "":
		return environment(name)
	case name == "":
		return version
	case strings.Contains(strings.ToLower(version), strings.ToLower(name)):
		return version
	default:
		return environment(name) + " · " + version
	}
}

func (app *desktop) dialog(ctx *ui.Context) {
	if app.showCode {
		remaining := time.Until(app.pairCode.ExpiresAt)
		if remaining <= 0 {
			app.showCode = false
		} else {
			ctx.After(remaining)
		}
		ui.Modal(ctx.Key("pair-result"), &app.showCode, func() {
			width, _ := ctx.Size()
			dialogWidth := min(500, width-96)
			ui.Column(ctx).Width(dialogWidth).Gap(12).Children(func() {
				dialogHeader(ctx, "group", "一次性配对码", "仅显示一次，请复制后交给该实例的管理员。", "info")
				code := dialogCard(ctx)
				code.Background(ui.Hex("#FFFFFF"))
				code.Gap(8)
				code.Children(func() {
					target := fmt.Sprintf("终端 #%d · %s · %s", app.pairTarget.ID, environment(app.pairTarget.OS), app.pairTarget.InstanceID)
					dialogField(ctx, "目标实例", target, 56)
					ui.Row(ctx).FillWidth().Height(1).Background(dialogLine)
					ui.Row(ctx).FillWidth().Justify(ui.Center).Padding(6, 0).Children(func() {
						ui.Text(ctx, app.pairCode.Code).Selectable().Bold().FontSize(22).TextColor(consoleAccent).SingleLine()
					})
				})
				dialogHint(ctx, fmt.Sprintf("一次性使用，%s 到期；关闭后不再显示。", stamp(app.pairCode.ExpiresAt)))
				_, closed := dialogFooter(ctx, "", "关闭", false, false)
				if closed {
					app.showCode = false
				}
			})
		})
		if !app.showCode {
			app.pairCode, app.pairTarget = fleet.PairCode{}, fleet.PairRequest{}
		}
	}
	ui.Modal(ctx.Key("confirm"), &app.confirm, func() {
		form := &app.form
		label := actions[form.kind]
		icon, tone, danger := actionDialogStyle(form.kind)
		width, height := ctx.Size()
		editing := form.kind == "rename" || form.kind == "group" || form.kind == "remove"
		binding := form.kind == "pair" || form.kind == "revoke"
		showTable := !editing && !binding && form.needsPreflightTable()
		dialogWidth := min(640, width-96)
		if !form.resolving() && !showTable && !binding {
			dialogWidth = min(520, width-96)
		}
		if form.resolving() {
			app.resolutionDialog(ctx, dialogWidth, icon, tone, danger, label)
			return
		}
		bodyHeight := min(max(height-190, 240), 560)
		if app.validation != "" {
			bodyHeight = min(max(height-254, 200), 520)
		}
		subtitle := fmt.Sprintf("已选 %d 台终端", len(form.terminals))
		if !editing && !binding && !showTable {
			subtitle = "操作对象 · " + dialogTargetSummary(form.terminals)
		}
		ui.Column(ctx).Width(dialogWidth).Gap(12).Children(func() {
			dialogHeader(ctx, icon, label, subtitle, tone)
			ui.Scroll(ctx).Width(dialogWidth).MaxHeight(bodyHeight).Gap(12).Children(func() {
				if editing || binding {
					app.formTargets(ctx, form)
				}
				app.formParameters(ctx, form, label)
				app.formNotices(ctx, form)
				if !editing && !binding {
					form.preview(ctx)
				}
			})
			if app.validation != "" {
				dialogNotice(ctx, "danger", app.validation)
			}
			back, submit := dialogFooter(ctx, "返回", "确认"+label, app.busy || form.kind == "acknowledge" && !form.checked, danger)
			if back {
				app.confirm = false
			}
			if submit {
				frozen, err := app.confirmedDraft()
				if err != nil {
					app.validation = err.Error()
					return
				}
				app.confirm = false
				app.refresh(ctx, &frozen)
			}
		})
	})
}

func taskName(kind string) string {
	if value := actions[kind]; value != "" {
		return value
	}
	return kind
}

func (app *desktop) resolutionDialog(ctx *ui.Context, width float32, icon, tone string, danger bool, label string) {
	form := &app.form
	_, height := ctx.Size()
	bodyHeight := min(max(height-250, 160), 320)
	if app.validation != "" {
		bodyHeight = min(max(height-314, 160), 260)
	}
	title := fmt.Sprintf("%s · 任务 #%d", label, form.job.ID)
	subtitle := fmt.Sprintf("终端 #%d · %s · %s", form.job.TerminalID, taskName(form.job.Type), taskStage(form.job))
	ui.Column(ctx).Width(width).Gap(12).Children(func() {
		dialogHeader(ctx, icon, title, subtitle, tone)
		ui.Scroll(ctx).Width(width).MaxHeight(bodyHeight).Gap(10).Children(func() {
			if form.job.Batch != "" || form.job.Message != "" {
				card := dialogCard(ctx)
				card.Gap(6)
				card.Children(func() {
					if form.job.Batch != "" {
						dialogField(ctx, "批次", form.job.Batch, 56)
					}
					if form.job.Message != "" {
						dialogField(ctx, "说明", form.job.Message, 56)
					}
				})
			}
			switch form.kind {
			case "cancel":
				dialogNotice(ctx, "info", "只取消这条尚未领取的排队任务，不影响同批次其他终端。")
			case "acknowledge":
				dialogNotice(ctx, "danger", "解除阻塞后可再次下发任务。原结果仍未证实，不会重试或标记为成功。")
				ui.Row(ctx).FillWidth().AlignItems(ui.Center).Children(func() {
					ui.Checkbox(ctx, &form.checked, "我已核对该终端的实际状态")
				})
			}
		})
		if app.validation != "" {
			dialogNotice(ctx, "danger", app.validation)
		}
		back, submit := dialogFooter(ctx, "返回", "确认"+label, app.busy || form.kind == "acknowledge" && !form.checked, danger)
		if back {
			app.confirm = false
		}
		if submit {
			frozen, err := app.confirmedDraft()
			if err != nil {
				app.validation = err.Error()
				return
			}
			app.confirm = false
			app.refresh(ctx, &frozen)
		}
	})
}

func (app *desktop) formTargets(ctx *ui.Context, form *draft) {
	card := dialogCard(ctx)
	card.Gap(6)
	card.Children(func() {
		dialogSectionTitle(ctx, "操作对象", fmt.Sprintf("%d 台终端", len(form.terminals)))
		ui.Column(ctx).FillWidth().Border(1, dialogLine).Radius(5).Background(ui.Hex("#FFFFFF")).Children(func() {
			rowsHeight := float32(min(max(len(form.terminals)*36, 36), 108))
			ui.Scroll(ctx).Height(rowsHeight).Children(func() {
				for _, terminal := range form.terminals {
					ui.Row(ctx).Height(36).PaddingX(10).Gap(8).AlignItems(ui.Center).
						BorderWidth(0, 0, 1, 0).BorderColor(dialogLine).Children(func() {
						ui.Textf(ctx, "#%d", terminal.ID).Width(34).FontSize(12).TextColor(consoleMuted).SingleLine()
						ui.Text(ctx, nameOf(terminal)).Grow(1).MinWidth(0).FontSize(13).TextColor(consoleText).SingleLine().
							Tooltip(nameOf(terminal))
						ip := strings.TrimSpace(terminal.Inventory.IP)
						if ip == "" {
							ip = "无 IP"
						}
						ui.Text(ctx, ip).Width(120).FontSize(12).TextColor(consoleMuted).SingleLine().TextAlign(ui.End)
					})
				}
			})
		})
	})
}

func (app *desktop) formParameters(ctx *ui.Context, form *draft, label string) {
	if switching(form.kind) && form.imageSource.device.ID != 0 {
		card := dialogCard(ctx)
		card.Gap(6)
		card.Children(func() {
			dialogSectionTitle(ctx, "同传计划", "只准备目标机")
			dialogField(ctx, "源", nameOf(form.imageSource.device)+" · "+systemInfo(form.imageSource.system), 56)
		})
		dialogNotice(ctx, "warn", preparationNotice)
	}
	switch form.kind {
	case "boot_system":
		card := dialogCard(ctx)
		card.Gap(8)
		card.Children(func() {
			dialogSectionTitle(ctx, "启动参数", "按本机清单精确匹配")
			ui.Row(ctx).FillWidth().Gap(16).AlignItems(ui.Start).Children(func() {
				ui.Field(ctx, "统一别名", func() {
					ui.TextInput(ctx.Key("alias"), &form.alias).Placeholder("例如 lab").Height(34)
				}).Grow(1).MinWidth(0)
				ui.Field(ctx, "启动模式", func() {
					ui.Row(ctx).Gap(10).AlignItems(ui.Center).Height(34).Children(func() {
						ui.Radio(ctx.Key("persist"), &form.mode, "persist", "持久模式")
						ui.Radio(ctx.Key("restore"), &form.mode, "restore", "还原模式")
					})
				})
			})
			ui.Text(ctx, "所选模式必须与清单一致，不会更改本机模式。缺少映像修订号时禁止启动。").
				FontSize(12).TextColor(consoleMuted).MaxLines(2).
				Tooltip("所选模式必须与清单一致，不会更改本机模式。缺少映像修订号时禁止启动。")
		})
	case "pair", "revoke":
		options := form.choices()
		if len(options) == 0 {
			return
		}
		card := dialogCard(ctx)
		card.Gap(8)
		card.Children(func() {
			dialogSectionTitle(ctx, "选择实例", "仅对这台终端生效")
			rowsHeight := float32(min(max(len(options)*32, 32), 136))
			ui.Scroll(ctx).Height(rowsHeight).Gap(6).Children(func() {
				for index, option := range options {
					ui.Radio(ctx.Key(index), &form.binding, option, environment(option.OS)+" · "+option.InstanceID)
				}
			})
		})
	case "rename", "group":
		prompt, hint := "新名称", "仅修改所选终端的显示名称"
		if form.kind == "group" {
			prompt, hint = "新分组，留空取消分组", "分组会同步到列表筛选条件"
		}
		card := dialogCard(ctx)
		card.Gap(8)
		card.Children(func() {
			dialogSectionTitle(ctx, prompt, hint)
			ui.TextInput(ctx.Key("value"), &form.value).Placeholder(prompt).Height(34)
		})
	case "notify":
		card := dialogCard(ctx)
		card.Gap(8)
		card.Children(func() {
			dialogSectionTitle(ctx, "通知内容", "最多 1024 字节")
			ui.TextArea(ctx.Key("message"), &form.message).Placeholder("输入要发送给终端的通知").Height(104)
		})
	case "assist":
		card := dialogCard(ctx)
		card.Gap(8)
		card.Children(func() {
			dialogSectionTitle(ctx, "协助请求", "说明问题便于对方准备")
			ui.TextInput(ctx.Key("assist-note"), &form.message).Placeholder("协助说明（选填）").Height(34)
			if assistance.Available() {
				if kit.Button(ctx, "打开本机协助程序").Height(32).PaddingX(14).Clicked() {
					if err := assistance.Launch(); err != nil {
						app.validation = err.Error()
					}
				}
			} else {
				dialogHint(ctx, "未检测到本机协助程序，请手动安装或启动。")
			}
		})
	case "shutdown", "reboot":
		card := dialogCard(ctx)
		card.Gap(8)
		card.Children(func() {
			dialogSectionTitle(ctx, "执行方式", "请先提醒用户保存工作")
			if form.supportsFastPower() {
				ui.Checkbox(ctx.Key("fast-power"), &form.fastPower, fmt.Sprintf("快速%s（%d 秒后执行）", label, fleet.FastPowerSeconds))
			}
			if !form.fastPower {
				ui.Row(ctx).FillWidth().AlignItems(ui.End).Gap(12).Children(func() {
					ui.Field(ctx, "延时分钟", func() {
						ui.TextInput(ctx.Key("minutes"), &form.minutes).Placeholder("1 至 60").Height(34)
					}).Width(180)
					ui.Text(ctx, "请输入 1–60 之间的整数分钟").FontSize(12).TextColor(consoleMuted)
				})
			}
		})
	}
}

func (app *desktop) formNotices(ctx *ui.Context, form *draft) {
	switch form.kind {
	case "enter_cloudos":
		if form.imageSource.device.ID == 0 {
			dialogNotice(ctx, "danger", "返回 CloudOS 会重启，请先保存工作。")
		}
	case "boot_system":
		if form.mode == "restore" {
			dialogNotice(ctx, "danger", "启用还原可能放弃临时内容，请先备份；返回 Windows / Linux 会重启，请先保存工作。")
		} else {
			dialogNotice(ctx, "danger", "返回 CloudOS 会重启，请先保存工作。")
		}
	case "pair":
		if len(form.choices()) == 0 {
			dialogNotice(ctx, "warn", "没有可选实例，请核对该设备的系统清单和绑定记录。")
		} else {
			dialogNotice(ctx, "info", "选择未绑定的实例。生成一次性配对码不会自动绑定设备。")
		}
	case "revoke":
		if len(form.choices()) == 0 {
			dialogNotice(ctx, "warn", "没有可选实例，请核对该设备的系统清单和绑定记录。")
		} else {
			dialogNotice(ctx, "danger", "撤销后该实例的凭据将失效，需重新配对。")
		}
	case "remove":
		dialogNotice(ctx, "danger", "移除后该终端的访问凭据将失效，需重新注册。")
	case "wake":
		dialogNotice(ctx, "info", "请确认网卡及网络支持网络唤醒。发送不代表已开机。")
	case "cancel_shutdown":
		dialogNotice(ctx, "info", "请求取消尚未执行的关机或重启计划。")
	case "assist":
		dialogNotice(ctx, "info", "仅发送协助请求。终端用户必须在场并同意。")
		dialogHint(ctx, assistance.Guidance())
	case "shutdown", "reboot":
		if form.fastPower {
			dialogNotice(ctx, "danger", "请先保存工作，确认后将很快执行。取消勾选可设置分钟延时。")
		} else {
			dialogNotice(ctx, "warn", "请提醒用户保存工作。延时执行（1–60 整分钟）")
		}
	}
}

func (form draft) needsPreflightTable() bool {
	if form.kind == "boot_system" {
		return true
	}
	for _, terminal := range form.terminals {
		if !form.check(terminal).eligible() {
			return true
		}
	}
	return false
}

func (form draft) preview(ctx *ui.Context) {
	counts := make(map[string]int)
	eligible := 0
	results := make([]preflight, len(form.terminals))
	for index, terminal := range form.terminals {
		results[index] = form.check(terminal)
		counts[results[index].stage]++
		if results[index].eligible() {
			eligible++
		}
	}
	card := dialogCard(ctx)
	card.Gap(8)
	card.Children(func() {
		ui.Row(ctx).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(ctx, "执行前检查").Bold().FontSize(13).TextColor(consoleText)
			ui.Spacer(ctx)
			ui.Textf(ctx, "将提交 %d/%d 台", eligible, len(form.terminals)).Bold().FontSize(12).TextColor(consoleText).
				SingleLine()
		})
		stages := make([]string, 0, len(counts))
		for _, stage := range []string{"直接执行", "需重启", "已阻止", "不支持", "冲突", "跳过", "待选择", "待确认", "请求唤醒"} {
			if counts[stage] != 0 {
				stages = append(stages, stage)
			}
		}
		if len(stages) > 0 {
			ui.ScrollHorizontal(ctx).FillWidth().Height(24).Gap(6).Children(func() {
				for _, stage := range stages {
					dialogBadge(ctx, fmt.Sprintf("%s %d", stage, counts[stage]), preflightTone(stage))
				}
			})
		}
		if !form.needsPreflightTable() {
			return
		}
		ui.Column(ctx).FillWidth().Border(1, dialogLine).Radius(5).Background(ui.Hex("#FFFFFF")).Children(func() {
			ui.Row(ctx).Height(30).PaddingX(10).Background(dialogCardBg).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(ctx, "设备").Width(196).FontSize(12).Bold().TextColor(consoleMuted)
				ui.Text(ctx, "预检").Width(84).FontSize(12).Bold().TextColor(consoleMuted)
				ui.Text(ctx, "原因 / 目标").Grow(1).FontSize(12).Bold().TextColor(consoleMuted)
			})
			rowsHeight := float32(min(max(len(form.terminals)*36, 36), 144))
			ui.Scroll(ctx.Key("checks")).Height(rowsHeight).Children(func() {
				for index, terminal := range form.terminals {
					result := results[index]
					name := fmt.Sprintf("#%d %s · %s", terminal.ID, nameOf(terminal), environment(terminal.Inventory.OS))
					ui.Row(ctx).Height(36).PaddingX(10).Gap(8).AlignItems(ui.Center).
						BorderWidth(0, 0, 1, 0).BorderColor(dialogLine).Children(func() {
						ui.Text(ctx, name).Width(196).FontSize(13).TextColor(consoleText).SingleLine().Tooltip(name)
						ui.Row(ctx).Width(84).Children(func() { dialogBadge(ctx, result.stage, preflightTone(result.stage)) })
						ui.Text(ctx, result.reason).Grow(1).MinWidth(0).FontSize(12).TextColor(consoleMuted).MaxLines(2).
							Tooltip(result.reason)
					})
				}
			})
		})
	})
}

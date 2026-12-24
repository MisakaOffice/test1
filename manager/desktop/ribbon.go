package main

import (
	"fmt"
	"time"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

const refreshInterval = 10 * time.Second

func outline(path string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="` + path + `"/></svg>`))
}

var toolIcons = map[string]*ui.SVG{
	"boot_system":     outline("M3 3h18v14H3zM12 17v4M8 21h8M10 7l5 3-5 3z"),
	"enter_cloudos":   outline("M7 17H5a4 4 0 0 1 0-8 7 7 0 0 1 14 0 4 4 0 0 1 0 8h-2M12 21V11M8 15l4-4 4 4"),
	"discover":        outline("M3 4h17v7M3 4v12h7M8 20h3M9 16v4M19 16a4 4 0 1 1-8 0 4 4 0 0 1 8 0M18 19l4 4"),
	"deploy":          outline("M3 3h18v14H3zM12 17v4M8 21h8M12 6v8M8 10l4 4 4-4"),
	"images":          outline("M4 5h16v14H4zM4 15l5-4 4 4 3-3 4 4M8 9h.01"),
	"cluster":         outline("M12 2 2 7l10 5 10-5-10-5ZM2 12l10 5 10-5M2 17l10 5 10-5"),
	"details":         outline("M3 3h18v14H3zM12 17v4M8 21h8M12 7v.1M12 10v3"),
	"group":           outline("M9 2h6v6H9zM2 16h6v6H2zM16 16h6v6h-6zM5 16v-4h14v4M12 8v4"),
	"rename":          outline("M14 5l5 5M4 20l5-1L22 6l-4-4L5 15l-1 5ZM14 21h8"),
	"remove":          outline("M3 4h18v13H3zM12 17v4M8 21h8M8 10h8"),
	"wake":            outline("M12 2v10M6 5a9 9 0 1 0 12 0"),
	"shutdown":        outline("M12 2v7M6 5a9 9 0 1 0 12 0M9 14h6"),
	"reboot":          outline("M4 10a8 8 0 1 1 1 7M4 4v6h6"),
	"cancel_shutdown": outline("M12 3a9 9 0 1 0 .01 0M12 7v5l3 2M18 17l5 5M23 17l-5 5"),
	"notify":          outline("M3 10h4l13-6v16L7 14H3zM7 10v4l2 7H6l-2-7M22 10v4"),
	"assist":          outline("M2 3h20v13h-8M10 16H2zM6 20h5M11 10l10 4-4 2 3 4-2 1-3-4-2 3z"),
	"refresh":         outline("M3 5v6h6M21 19v-6h-6M3 11a9 9 0 0 1 17-3M21 13a9 9 0 0 1-17 3"),
	"about":           outline("M12 3a9 9 0 1 0 0 18a9 9 0 1 0 0-18M12 11v5M12 7v1"),
	"logs":            outline("M5 3h10l4 4v14H5zM9 9h3M9 13h6M9 17h6"),
	"more":            outline("M5 12h.01M12 12h.01M19 12h.01"),
	"down":            outline("M6 9l6 6 6-6"),
	"up":              outline("M6 15l6-6 6 6"),
	"sort":            outline("M7 9l5-5 5 5M7 15l5 5 5-5"),
	"export":          outline("M12 3v12M7 10l5 5 5-5M4 21h16"),
	"close":           outline("M6 6l12 12M18 6L6 18"),
}

var pageIcons = map[string]*ui.SVG{
	"终端管理": outline("M3 4h18v13H3zM8 21h8M12 17v4"),
	"映像管理": outline("M4 5h16v14H4zM4 15l5-4 4 4 3-3 4 4M8 9h.01"),
	"集群概览": outline("M3 3h8v8H3zM13 3h8v8h-8zM3 13h8v8H3zM13 13h8v8h-8z"),
	"任务中心": outline("M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01"),
	"操作审计": outline("M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6zM9 12l2 2 4-4"),
	"连接设置": outline("M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8zM12 2v3M12 19v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M2 12h3M19 12h3M4.9 19.1L7 17M17 7l2.1-2.1"),
}

func (app *desktop) ribbon(ctx *ui.Context, width float32, rows []fleet.Terminal) {
	theme := ctx.Theme()
	compact := width < 1180
	ready := app.client != nil && app.syncError == "" && !app.busy
	count := len(targets(rows, app.selected))
	shortLabels := map[string]string{
		"discover": "发现", "deploy": "部署", "details": "信息", "group": "分组", "remove": "移除",
		"wake": "开机", "shutdown": "关机", "reboot": "重启", "enter_cloudos": "返回",
		"boot_system": "启动", "notify": "通知", "assist": "协助", "images": "映像", "more": "更多",
	}
	buttonLabels := map[string]string{
		"discover": "主动发现", "deploy": "一键部署", "details": "设备信息", "group": "调整分组", "remove": "移除终端",
		"wake": "开机唤醒", "shutdown": "关机", "reboot": "重启", "enter_cloudos": "返回 CloudOS", "boot_system": "启动系统",
		"notify": "发送通知", "assist": "请求协助", "images": "映像管理", "more": "更多操作",
	}
	needsSelection := map[string]bool{
		"details": true, "group": true, "remove": true, "wake": true, "shutdown": true, "reboot": true,
		"enter_cloudos": true, "boot_system": true, "notify": true, "assist": true,
	}
	buttonHeight := float32(46)
	if compact {
		buttonHeight = 42
	}
	makeButton := func(kind string) {
		label := buttonLabels[kind]
		visible := label
		if compact {
			if short := shortLabels[kind]; short != "" {
				visible = short
			}
		}
		hardDisabled := app.busy
		if app.client == nil || app.syncError != "" {
			switch kind {
			case "discover", "deploy", "images", "more":
			default:
				hardDisabled = true
			}
		}
		button := ui.ButtonBase(ctx.Key(kind)).Column().Center().Width(0).Grow(1).Height(buttonHeight).Gap(2).
			Label(label).Radius(4).Cursor(ui.CursorPointer).Disabled(hardDisabled)
		if hardDisabled {
			button.Tooltip("等待连接管理服务")
		} else if compact {
			button.Tooltip(label)
		}
		if button.Hovered() && !hardDisabled {
			button.Background(ui.Hex("#F4F8FE"))
		}
		button.Children(func() {
			ui.Icon(ctx, toolIcons[kind]).FontSize(19).TextColor(theme.Accent)
			size := float32(12)
			if compact {
				size = 11
			}
			ui.Row(ctx).Gap(2).AlignItems(ui.Center).Children(func() {
				ui.Text(ctx, visible).FontSize(size).TextColor(ui.Hex("#4B5563")).SingleLine()
				if kind == "more" {
					ui.Icon(ctx, toolIcons["down"]).FontSize(9).TextColor(theme.TextMuted)
				}
			})
		})
		if kind == "more" {
			button.PopoverMenuButton(func(options *ui.Menu) {
				many := ready && count > 0
				if options.Item("取消关机计划…").Disabled(!many).Chosen() {
					app.prepare("cancel_shutdown", rows)
				}
				options.Separator()
				if options.Item("导出诊断日志").Disabled(app.busy).Chosen() {
					app.exportLogs(ctx)
				}
				if options.Item("刷新设备状态").Disabled(!ready).Chosen() {
					app.refresh(ctx, nil)
				}
				if options.Item("重置筛选").Chosen() {
					app.filter = filter{status: "全部状态", group: "全部分组"}
					clear(app.selected)
					app.hint = ""
					app.rows.ScrollTo(0, ui.Start)
					ctx.Invalidate()
				}
			})
		} else if button.Clicked() {
			if hardDisabled {
				return
			}
			switch kind {
			case "discover", "deploy":
				app.hint = ""
				app.network.show(kind)
			case "images":
				app.page, app.detail, app.hint = "映像管理", false, ""
			case "details":
				if count != 1 {
					app.hint = "请先勾选一台终端，再查看设备信息。"
					ctx.Invalidate()
					return
				}
				app.focus = targets(rows, app.selected)[0]
				app.detail, app.hint = true, ""
			default:
				if needsSelection[kind] && count == 0 {
					app.hint = "请先勾选需要操作的终端，再点击工具栏功能。"
					ctx.Invalidate()
					return
				}
				app.hint = ""
				app.prepare(kind, rows)
			}
		}
	}
	panelBody := func(key string, weight float32, caption string, body func()) {
		ui.Column(ctx.Key(key)).Grow(weight).Width(0).Height(70).Justify(ui.Center).AlignItems(ui.Center).Gap(2).Children(func() {
			ui.Row(ctx).FillWidth().Justify(ui.Center).Children(func() {
				ui.Text(ctx, caption).FontSize(11).TextColor(ui.Hex("#9AA1AC")).SingleLine().Tooltip(caption)
			})
			ui.Row(ctx).FillWidth().AlignItems(ui.Center).Children(body)
		})
	}
	deployCaption := "① 主动发现 → ② 一键部署 → ③ 选择设备 → ④ 下发操作"
	if compact {
		deployCaption = "设备部署"
	}
	ui.Row(ctx).Gap(10).FillWidth().Height(80).PaddingX(10).AlignItems(ui.Center).Background(theme.Surface).Radius(4).
		Border(1, consoleBorder).Shadow(0, 1, 4, 0, ui.RGBA(28, 29, 30, 0.06)).Children(func() {
		panelBody("ribbon-deploy", 5, deployCaption, func() {
			for _, kind := range []string{"discover", "deploy", "details", "group", "remove"} {
				makeButton(kind)
			}
		})
		ui.Box(ctx).Size(1, 50).Background(ui.Hex("#ECEFF3"))
		panelBody("ribbon-common", 9, "通用功能", func() {
			for groupIndex, group := range [][]string{
				{"wake", "shutdown", "reboot"},
				{"enter_cloudos", "boot_system"},
				{"notify", "assist"},
				{"images", "more"},
			} {
				if groupIndex > 0 {
					ui.Box(ctx).Size(1, 28).Background(ui.Hex("#E9ECF1"))
				}
				ui.Row(ctx).Grow(float32(len(group))).Width(0).AlignItems(ui.Center).Children(func() {
					for _, kind := range group {
						makeButton(kind)
					}
				})
			}
		})
	})
}

func (app *desktop) searchBar(ctx *ui.Context, width float32, rows []fleet.Terminal) {
	theme := ctx.Theme()
	criteria := &app.filter
	wrapped := width < 1150
	selected := len(targets(rows, app.selected))
	query := func() {
		ui.Radio(ctx.Key("text"), &criteria.byIP, false, "设备搜索")
		ui.Radio(ctx.Key("range"), &criteria.byIP, true, "IP 范围")
		if criteria.byIP {
			ui.TextInput(ctx.Key("start"), &criteria.first).Label("起始IP").Placeholder("起始 IP").Width(126).Height(32)
			kit.Muted(ctx, "—")
			ui.TextInput(ctx.Key("end"), &criteria.last).Label("结束IP").Placeholder("结束 IP").Width(126).Height(32)
		} else {
			ui.TextInput(ctx.Key("search"), &criteria.query).Label("搜索终端").Placeholder("名称、主机名、IP 或 MAC").Height(32).Width(250)
		}
		if kit.Primary(ctx, "搜索").Height(32).PaddingX(14).Disabled(criteria.rangeError() != "").Clicked() {
			app.limitSelection(criteria.match(app.data.Terminals))
			app.hint = ""
			if app.client != nil && !app.busy {
				app.refresh(ctx, nil)
			}
		}
		reset := ui.ButtonBase(ctx.Key("reset")).Label("重置").Height(30).PaddingX(5).Radius(4).Cursor(ui.CursorPointer)
		reset.Children(func() {
			ui.Text(ctx, "重置").FontSize(13).TextColor(theme.Accent)
		})
		if reset.Clicked() {
			*criteria = filter{status: "全部状态", group: "全部分组"}
			clear(app.selected)
			app.hint = ""
			app.rows.ScrollTo(0, ui.Start)
			ctx.Invalidate()
		}
		count := ui.Text(ctx, fmt.Sprintf("共 %d 台，已选 %d 台", len(rows), selected)).FontSize(13).SingleLine()
		if selected > 0 {
			count.TextColor(theme.Accent).Bold()
		} else {
			count.TextColor(theme.TextMuted)
		}
		if selected > 0 {
			clearButton := ui.ButtonBase(ctx.Key("clear-selection")).Label("清除选择").Size(22, 22).Radius(3).
				Tooltip("清除选择").Cursor(ui.CursorPointer)
			if clearButton.Hovered() {
				clearButton.Background(ui.Hex("#F0F5FD"))
			}
			clearButton.Children(func() {
				ui.Icon(ctx, toolIcons["close"]).FontSize(11).TextColor(theme.TextMuted)
			})
			if clearButton.Clicked() {
				clear(app.selected)
				app.hint = ""
				ctx.Invalidate()
			}
		}
	}
	filters := func() {
		ui.Select(ctx.Key("status"), &criteria.status, []string{"全部状态", "在线", "离线"}).MinWidth(108).Width(108).Height(31)
		ui.Select(ctx.Key("groups"), &criteria.group, append([]string{"全部分组"}, sortedGroups(app.data.Terminals)...)).MinWidth(116).Width(116).Height(31)
	}
	actions := func() {
		refresh := ui.ButtonBase(ctx.Key("refresh")).Size(32, 32).Label("刷新").Tooltip("刷新设备状态").
			Background(theme.Surface).Border(1, ui.Hex("#D9DEE7")).Radius(4).
			Disabled(app.client == nil || app.busy).Cursor(ui.CursorPointer)
		if refresh.Hovered() && app.client != nil && !app.busy {
			refresh.Background(ui.Hex("#F5F8FD"))
		}
		refresh.Children(func() {
			ui.Icon(ctx, toolIcons["refresh"]).FontSize(15).TextColor(consoleMuted)
		})
		if refresh.Clicked() {
			app.hint = ""
			app.refresh(ctx, nil)
		}
		exportDisabled := len(rows) == 0 || app.busy
		export := ui.ButtonBase(ctx.Key("export")).Label("导出列表").Height(32).PaddingX(10).Gap(5).Radius(4).
			Background(theme.Surface).Border(1, ui.Hex("#D9DEE7")).Disabled(exportDisabled).Cursor(ui.CursorPointer)
		if export.Hovered() && !exportDisabled {
			export.Background(ui.Hex("#F5F8FD"))
		}
		export.Children(func() {
			ui.Icon(ctx, toolIcons["export"]).FontSize(14).TextColor(theme.Accent)
			ui.Text(ctx, "导出列表").FontSize(13).TextColor(theme.Accent)
		})
		if export.Clicked() {
			app.export(ctx, rows)
		}
	}
	ui.Row(ctx).AlignItems(ui.Center).Gap(8).Children(func() {
		query()
		ui.Spacer(ctx)
		if !wrapped {
			filters()
			actions()
		}
	})
	if wrapped {
		ui.Row(ctx).AlignItems(ui.Center).Gap(8).Children(func() { filters(); ui.Spacer(ctx); actions() })
	}
	if message := criteria.rangeError(); message != "" {
		ui.Text(ctx, message).TextColor(ctx.Theme().Danger)
	}
}

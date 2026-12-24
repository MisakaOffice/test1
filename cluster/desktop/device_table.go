package main

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type column struct {
	title          string
	width, minimum float32
}

var columns = []column{
	{"设备名称", 126, 0}, {"工具连接", 90, 0}, {"设备IP", 118, 0}, {"公网连接", 86, 1040}, {"当前系统", 140, 0},
	{"设备类型", 76, 930}, {"IP类型", 68, 1080}, {"云桌面版本", 106, 1110}, {"GuestTool版本", 108, 1170}, {"设备分组", 88, 1000},
}

const actionColumnWidth float32 = 158

func cellValue(device fleet.Terminal, title string) string {
	switch title {
	case "设备名称":
		return nameOf(device)
	case "工具连接":
		if device.Online {
			return "已连接"
		}
		return "离线"
	case "设备IP":
		return device.Inventory.IP
	case "公网连接":
		return publicConnection(device)
	case "环境":
		return environment(device.Inventory.OS)
	case "设备类型":
		return deviceType(device)
	case "IP类型":
		return ipMode(device)
	case "云桌面版本":
		return cloudOSVersion(device)
	case "GuestTool版本", "代理版本":
		return guestToolVersion(device)
	case "当前实例":
		return device.InstanceID
	case "映像修订":
		return currentSystem(device).Revision
	case "模式":
		return modeName(currentSystem(device).Mode)
	case "当前系统":
		if device.Inventory.OS == "cloudos" {
			return "云桌面系统"
		}
		if system := currentSystem(device); system.Name != "" {
			return system.Name
		}
		if device.Inventory.Version != "" {
			return device.Inventory.Version
		}
		return device.Inventory.OS
	case "设备分组":
		return groupName(device.Group)
	case "登录状态":
		if !device.Online {
			return ""
		}
		if device.Metrics.LoggedIn {
			return "已登录"
		}
		return "未登录"
	case "最近心跳":
		return stamp(device.LastSeen)
	case "MAC 地址":
		return device.Inventory.MAC
	}
	return ""
}

func (app *desktop) deviceTable(ctx *ui.Context, width float32, rows []fleet.Terminal) {
	theme := ctx.Theme()
	visible := make([]column, 0, len(columns))
	var total float32
	for _, col := range columns {
		if width >= col.minimum {
			visible = append(visible, col)
			total += col.width
		}
	}
	scale := (width - 270) / total
	for index := range visible {
		visible[index].width *= scale
	}
	count := len(targets(rows, app.selected))
	ui.Row(ctx).Height(38).PaddingX(10).AlignItems(ui.Center).Background(ui.Hex("#F7F8FA")).Radius(3).Children(func() {
		all := ui.CheckOff
		if count > 0 && count == len(rows) {
			all = ui.CheckOn
		} else if count > 0 {
			all = ui.CheckMixed
		}
		box := ui.CheckboxState(ctx.Key("all"), &all, "").Label("全选筛选结果").Width(36).Disabled(len(rows) == 0)
		if box.Changed() {
			clear(app.selected)
			app.hint = ""
			if all == ui.CheckOn {
				for _, device := range rows {
					app.selected[device.ID] = true
				}
			}
			ctx.Invalidate()
		}
		for _, col := range visible {
			button := ui.ButtonBase(ctx.Key(col.title)).Width(col.width).Height(38).Justify(ui.Start).Gap(3).Label(col.title).Cursor(ui.CursorPointer)
			button.Children(func() {
				ui.Text(ctx, col.title).FontSize(13).Bold().TextColor(ui.Hex("#3C434E")).SingleLine()
				icon, tint := "sort", ui.Hex("#B4BAC0")
				if app.filter.sortBy == col.title {
					icon, tint = "up", theme.Accent
					if app.filter.descending {
						icon = "down"
					}
				}
				ui.Icon(ctx, toolIcons[icon]).FontSize(13).TextColor(tint)
			})
			if button.Clicked() {
				app.filter.descending = app.filter.sortBy == col.title && !app.filter.descending
				app.filter.sortBy = col.title
				app.rows.ScrollTo(0, ui.Start)
				ctx.Invalidate()
			}
		}
		ui.Text(ctx, "操作").Bold().FontSize(13).TextColor(ui.Hex("#3C434E")).PaddingX(6).Width(actionColumnWidth)
	})
	if len(rows) == 0 {
		ui.Column(ctx).Grow(1).Center().Gap(9).Children(func() {
			ui.Column(ctx).Size(64, 64).Radius(32).Background(ui.Hex("#F0F6FF")).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Icon(ctx, toolIcons["details"]).FontSize(28).TextColor(theme.Accent)
			})
			if len(app.data.Terminals) == 0 {
				ui.Text(ctx, "暂无已接入设备").Bold().FontSize(15).TextColor(consoleText)
				ui.Text(ctx, "点击上方「主动发现」搜索局域网终端，或等待终端自动接入。").FontSize(13).TextColor(theme.TextMuted).TextAlign(ui.Center)
			} else {
				ui.Text(ctx, "没有符合当前筛选条件的设备").Bold().FontSize(15).TextColor(consoleText)
				kit.Muted(ctx, "请调整搜索条件、状态或设备分组筛选。")
			}
		})
		return
	}
	app.rows.Key = func(index int) any { return rows[index].ID }
	latest := make(map[int64]fleet.Task)
	for _, task := range app.data.Tasks {
		if previous, ok := latest[task.TerminalID]; !ok || task.ID > previous.ID {
			latest[task.TerminalID] = task
		}
	}
	ui.List(ctx, &app.rows, len(rows), func(index int) {
		device := rows[index]
		selected := app.selected[device.ID]
		line := ui.Row(ctx).PaddingX(10).Height(46).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(ui.Hex("#F0F2F5"))
		if selected {
			line.Background(ui.Hex("#EBF3FF"))
		} else if line.Hovered() {
			line.Background(ui.Hex("#F7FAFF"))
		}
		line.Children(func() {
			if ui.Checkbox(ctx, &selected, "").Label("选择 " + nameOf(device)).Width(36).Changed() {
				app.selected[device.ID] = selected
				app.hint = ""
				ctx.Invalidate()
			}
			for _, col := range visible {
				value := cellValue(device, col.title)
				if value == "" {
					value = "—"
				}
				ui.Row(ctx).Width(col.width).Padding(0, 7, 0, 0).AlignItems(ui.Center).Gap(6).Children(func() {
					if col.title == "工具连接" {
						color := ui.Hex("#A6B0BE")
						if device.Online {
							color = consoleGreen
						}
						ui.Box(ctx).Size(7, 7).Radius(4).Background(color)
					} else if col.title == "公网连接" && value != "—" {
						color := consoleGreen
						if value == "局域网" {
							color = consoleAmber
						}
						ui.Box(ctx).Size(7, 7).Radius(4).Background(color)
					}
					secondary := ""
					if col.title == "工具连接" {
						if task, found := latest[device.ID]; found {
							secondary = taskStage(task)
						}
					} else if col.title == "当前系统" && width < 1170 {
						secondary = systemMeta(currentSystem(device))
					} else if col.title == "设备名称" && !device.Online {
						secondary = stamp(device.LastSeen)
					}
					ui.Column(ctx).Grow(1).MinWidth(0).Children(func() {
						tip := value
						if col.title == "公网连接" && value != "—" {
							tip = "当前管理连接：" + value + "；未配置公网中继时显示局域网"
						}
						ui.Text(ctx, value).FontSize(13).SingleLine().Tooltip(tip)
						if secondary != "" {
							kit.Muted(ctx, secondary).FontSize(11).SingleLine().Tooltip(secondary)
						}
					})
				})
			}
			menu := ui.ButtonBase(ctx.Key("command")).Label("指令 " + nameOf(device)).Height(30).Width(52).Gap(2).Cursor(ui.CursorPointer).Disabled(app.busy || app.syncError != "" || app.client == nil)
			menu.Children(func() {
				ui.Text(ctx, "指令").FontSize(13).TextColor(theme.Accent)
				ui.Icon(ctx, toolIcons["down"]).FontSize(12).TextColor(theme.Accent)
			})
			menu.PopoverMenuButton(func(options *ui.Menu) {
				for groupIndex, group := range [][]string{
					{"wake", "shutdown", "reboot", "cancel_shutdown"},
					{"boot_system", "enter_cloudos"},
					{"notify", "assist"},
					{"group", "rename"},
					{"pair", "revoke"},
					{"remove"},
				} {
					if groupIndex > 0 {
						options.Separator()
					}
					for _, kind := range group {
						if options.Item(actions[kind] + "…").Chosen() {
							app.prepareTargets(kind, []fleet.Terminal{device}, true)
						}
					}
				}
			})
			ui.Box(ctx).Size(1, 14).Background(ui.Hex("#E5E8EE")).MarginX(3)
			if ui.Button(ctx, "详情").Label("详情 " + nameOf(device)).FontSize(13).BorderWidth(0).Background(ui.Color{}).PaddingX(4).Height(28).TextColor(theme.Accent).Clicked() {
				app.focus = device.ID
				app.detail = true
				app.hint = ""
				ctx.Invalidate()
			}
			if ui.Button(ctx, "移除").Label("移除 " + nameOf(device)).FontSize(13).BorderWidth(0).Background(ui.Color{}).PaddingX(4).Height(28).TextColor(theme.TextMuted).Clicked() {
				app.prepareTargets("remove", []fleet.Terminal{device}, true)
			}
		})
	}).Grow(1)
}

func writeDevices(output io.Writer, rows []fleet.Terminal) error {
	if _, err := io.WriteString(output, "\ufeff"); err != nil {
		return err
	}
	writer := csv.NewWriter(output)
	writer.UseCRLF = true
	record := make([]string, len(columns))
	for index, col := range columns {
		record[index] = col.title
	}
	if err := writer.Write(record); err != nil {
		return err
	}
	for _, device := range rows {
		for index, col := range columns {
			value := cellValue(device, col.title)
			trimmed := strings.TrimSpace(value)
			if len(trimmed) > 0 && strings.ContainsAny(trimmed[:1], "=+-@") {
				value = "'" + value
			}
			record[index] = value
		}
		if err := writer.Write(record); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

func saveExport(path string, write func(io.Writer) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".cluster-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = write(file); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (app *desktop) export(ctx *ui.Context, rows []fleet.Terminal) {
	app.run(ctx, func(context.Context) func() {
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Title: "导出筛选后的设备列表", DefaultPath: "设备列表-" + time.Now().Format("20060102-150405") + ".csv", Filters: []mygo.FileFilter{{Name: "CSV", Extensions: []string{"csv"}}}})
		if err == nil && path != "" {
			err = saveExport(path, func(output io.Writer) error { return writeDevices(output, rows) })
		}
		return func() {
			if err != nil {
				app.problem = "导出失败：" + err.Error()
			} else if path != "" {
				app.notice = "设备列表已导出到 " + path
			}
		}
	})
}

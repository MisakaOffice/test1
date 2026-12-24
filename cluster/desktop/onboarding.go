package main

import (
	"context"
	"fmt"
	"strings"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type approvalService interface {
	Approve(context.Context, []string) error
}

const approvalLimit = 1024

type pendingPanel struct {
	visible  bool
	selected map[string]fleet.PendingDevice
	rows     ui.ListState
}

func (panel *pendingPanel) update(data fleet.Snapshot) {
	if len(data.Terminals) == 0 && len(data.Pending) > 0 {
		panel.visible = true
	} else if len(data.Pending) == 0 && len(data.Terminals) > 0 {
		panel.visible = false
	}
	keep := make(map[string]fleet.PendingDevice)
	for _, device := range data.Pending {
		if previous, ok := panel.selected[device.ID]; ok && previous == device {
			keep[device.ID] = device
		}
	}
	panel.selected = keep
}

func (app *desktop) pendingIDs() []string {
	var ids []string
	seen := make(map[string]bool)
	for _, device := range app.data.Pending {
		if strings.TrimSpace(device.ID) == "" || seen[device.ID] {
			return nil
		}
		seen[device.ID] = true
		if previous, ok := app.onboarding.selected[device.ID]; ok && previous == device {
			ids = append(ids, device.ID)
		}
	}
	return ids
}

func (app *desktop) approvePending(ctx *ui.Context) {
	client := app.client
	approver, supported := client.(approvalService)
	ids := app.pendingIDs()
	if !supported || app.busy || app.syncError != "" || len(ids) == 0 || len(ids) > approvalLimit || !app.onboarding.visible {
		return
	}
	app.problem, app.notice = "", ""
	app.run(ctx, func(request context.Context) func() {
		issue := approver.Approve(request, ids)
		data, err := client.Snapshot(request)
		return func() {
			clear(app.onboarding.selected)
			if issue != nil {
				app.problem = "接入请求未确认，请刷新核对后再选择：" + issue.Error()
			} else {
				app.notice = fmt.Sprintf("已批准 %d 台设备接入，等待终端上线。", len(ids))
			}
			if err != nil {
				app.disconnected(err)
				return
			}
			app.accept(data)
		}
	})
}

func (app *desktop) onboardingBar(ctx *ui.Context) {
	panel := &app.onboarding
	theme := ctx.Theme()
	pending := len(app.data.Pending)
	discoveryState := "自动发现 · 每 10 秒刷新，接入前请核对设备身份"
	if app.data.DiscoveryError != "" {
		discoveryState = "自动发现异常：" + app.data.DiscoveryError
	} else if app.client == nil || app.syncError != "" {
		discoveryState = "自动发现 · 等待连接管理服务"
	}
	if pending == 0 && !panel.visible {
		color := consoleGreen
		if app.data.DiscoveryError != "" {
			color = consoleAmber
		} else if app.client == nil || app.syncError != "" {
			color = ui.Hex("#B4BAC0")
		}
		ui.Row(ctx).FillWidth().Height(22).AlignItems(ui.Center).Gap(7).Children(func() {
			ui.Box(ctx).Size(6, 6).Radius(3).Background(color)
			ui.Text(ctx, discoveryState).FontSize(12).TextColor(theme.TextMuted).Grow(1).MinWidth(0).SingleLine().Tooltip(discoveryState)
		})
		return
	}
	if !panel.visible {
		ui.Row(ctx).FillWidth().Height(36).PaddingX(10).AlignItems(ui.Center).Gap(8).
			Background(ui.Hex("#FFF8E9")).Border(1, ui.Hex("#FFE1AD")).Radius(4).Children(func() {
			ui.Box(ctx).Size(6, 6).Radius(3).Background(consoleAmber)
			ui.Textf(ctx, "发现 %d 台待接入终端，请核对设备身份后再接入。", pending).
				Grow(1).MinWidth(0).FontSize(13).TextColor(ui.Hex("#8A5600")).SingleLine().
				Tooltip("请核对主机名、IP、系统和 MAC 后再接入")
			ui.Textf(ctx, "已接入 %d 台", len(app.data.Terminals)).FontSize(12).TextColor(theme.TextMuted).SingleLine()
			pendingButton := ui.ButtonBase(ctx.Key("pending-open")).Label("待接入").Height(26).PaddingX(10).Radius(4).
				Background(theme.Surface).Border(1, ui.Hex("#F0C36A")).Cursor(ui.CursorPointer)
			pendingButton.Children(func() {
				ui.Textf(ctx, "待接入 %d", pending).FontSize(12).TextColor(ui.Hex("#9A5B00")).Bold()
			})
			if pendingButton.Clicked() {
				panel.visible, app.detail, app.hint = true, false, ""
				clear(panel.selected)
				panel.rows.ScrollTo(0, ui.Start)
				ctx.Invalidate()
			}
		})
		return
	}
	ui.Row(ctx).FillWidth().Height(32).AlignItems(ui.Center).Gap(6).Children(func() {
		for _, tab := range []struct {
			label string
			count int
			show  bool
		}{{"已接入", len(app.data.Terminals), false}, {"待接入", pending, true}} {
			active := panel.visible == tab.show
			button := ui.ButtonBase(ctx.Key(tab.label)).Label(tab.label).Height(27).PaddingX(10).Radius(4).Cursor(ui.CursorPointer)
			if active {
				button.Background(theme.Accent)
			} else {
				button.Background(theme.Surface).Border(1, theme.Border)
			}
			button.Children(func() {
				text := ui.Text(ctx, fmt.Sprintf("%s %d", tab.label, tab.count)).FontSize(12)
				if active {
					text.TextColor(ui.Hex("#FFFFFF")).Bold()
				} else {
					text.TextColor(ui.Hex("#4B5563"))
				}
			})
			if button.Clicked() && !active {
				panel.visible, app.detail, app.hint = tab.show, false, ""
				clear(panel.selected)
				panel.rows.ScrollTo(0, ui.Start)
				ctx.Invalidate()
			}
		}
		if issue := app.data.DiscoveryError; issue != "" {
			ui.Text(ctx, "自动发现异常："+issue).FontSize(12).TextColor(theme.Warning).Grow(1).MinWidth(0).SingleLine().Tooltip(issue)
		} else {
			ui.Text(ctx, discoveryState).FontSize(12).TextColor(theme.TextMuted).Grow(1).MinWidth(0).SingleLine().Tooltip(discoveryState)
		}
		if kit.Button(ctx, "刷新").Height(28).Disabled(app.client == nil || app.busy).Clicked() {
			app.refresh(ctx, nil)
		}
	})
}

func (app *desktop) pendingTable(ctx *ui.Context, width float32) {
	panel := &app.onboarding
	if panel.selected == nil {
		panel.selected = make(map[string]fleet.PendingDevice)
	}
	rows := app.data.Pending
	_, supported := app.client.(approvalService)
	disabled := !supported || app.busy || app.syncError != ""
	count := len(app.pendingIDs())
	consoleCard(ctx).Grow(1).MinHeight(0).Children(func() {
		ui.Row(ctx).AlignItems(ui.Center).Gap(12).Children(func() {
			kit.Title(ctx, "待接入设备")
			kit.Muted(ctx, fmt.Sprintf("共 %d 台，已选 %d 台", len(rows), count))
			ui.Spacer(ctx)
			if kit.Primary(ctx, "一键接入").Disabled(disabled || count == 0 || count > approvalLimit).Clicked() {
				app.approvePending(ctx)
			}
		})
		if count > approvalLimit {
			ui.Textf(ctx, "每批最多接入 %d 台，请减少勾选数量。", approvalLimit).TextColor(ctx.Theme().Warning)
		} else if !supported && app.client != nil {
			ui.Text(ctx, "当前服务不支持批量接入，请升级管理服务。").TextColor(ctx.Theme().Warning)
		} else {
			kit.Muted(ctx, "请核对机名、IP、系统和 MAC，只勾选可信设备。新发现的设备不会自动选中。")
		}
		if len(rows) == 0 {
			ui.Column(ctx).Grow(1).Center().Gap(9).Children(func() {
				ui.Icon(ctx, toolIcons["discover"]).FontSize(34).TextColor(ctx.Theme().Accent)
				ui.Text(ctx, "暂无待接入设备").Bold()
				kit.Muted(ctx, "请确认终端已启动管理服务，并与管理端处于同一网络。")
			})
			return
		}
		nameWidth, ipWidth := min(240, width*0.19), min(220, width*0.18)
		osWidth, macWidth := min(135, width*0.12), float32(158)
		ui.Row(ctx).AlignItems(ui.Center).Height(38).Gap(8).PaddingX(9).Background(ui.Hex("#F7F8FA")).Radius(3).Children(func() {
			all := ui.CheckOff
			if count == len(rows) {
				all = ui.CheckOn
			} else if count > 0 {
				all = ui.CheckMixed
			}
			if ui.CheckboxState(ctx.Key("pending-all"), &all, "").Label("全选待接入设备").Width(30).Disabled(disabled).Changed() {
				clear(panel.selected)
				if all == ui.CheckOn {
					for _, device := range rows {
						panel.selected[device.ID] = device
					}
				}
				ctx.Invalidate()
			}
			imageText(ctx, "机名", nameWidth).Bold()
			imageText(ctx, "IP 地址", ipWidth).Bold()
			imageText(ctx, "系统", osWidth).Bold()
			imageText(ctx, "MAC 地址", macWidth).Bold()
			imageText(ctx, "实例", 0).Bold()
		})
		panel.rows.Key = func(index int) any { return rows[index].ID }
		ui.List(ctx.Key("pending"), &panel.rows, len(rows), func(index int) {
			device := rows[index]
			_, selected := panel.selected[device.ID]
			line := ui.Row(ctx).AlignItems(ui.Center).Height(46).Gap(8).PaddingX(9).BorderWidth(0, 0, 1, 0).BorderColor(ui.Hex("#F0F2F5"))
			if selected {
				line.Background(ui.Hex("#EBF3FF"))
			}
			line.Children(func() {
				if ui.Checkbox(ctx, &selected, "").Label("选择待接入 " + device.Name).Width(30).Disabled(disabled).Changed() {
					if selected {
						panel.selected[device.ID] = device
					} else {
						delete(panel.selected, device.ID)
					}
					ctx.Invalidate()
				}
				imageText(ctx, device.Name, nameWidth).Bold()
				imageText(ctx, device.IP, ipWidth)
				imageText(ctx, environment(device.OS), osWidth)
				imageText(ctx, device.MAC, macWidth)
				imageText(ctx, device.InstanceID, 0)
			})
		}).Grow(1)
	})
}

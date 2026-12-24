package main

import (
	"fmt"
	"slices"
	"strings"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

const preparationNotice = "仅准备目标机：会重启，未开始传输。接收与写盘必须在目标机另行授权。"

var imageStates = map[string]string{
	"current": "一致", "incremental": "增量", "full": "全量", "conflict": "冲突", "unknown": "未知", "newer": "目标更新",
}

func imageText(ctx *ui.Context, value string, width float32) ui.Element {
	if value == "" {
		value = "—"
	}
	text := ui.Text(ctx, value).FontSize(13).SingleLine().MinWidth(0).Tooltip(value)
	if width == 0 {
		return text.Grow(1)
	}
	return text.Width(width)
}

func imageDevice(ctx *ui.Context, device fleet.Terminal, width float32) {
	ui.Column(ctx).Width(width).Gap(3).Children(func() {
		imageText(ctx, nameOf(device), width).Bold().Tooltip(fmt.Sprintf("#%d · %s · %s", device.ID, nameOf(device), device.Inventory.IP))
		state := groupName(device.Group) + " · " + environment(device.Inventory.OS)
		color := ctx.Theme().TextMuted
		if !device.Online {
			state, color = "离线 · "+state, ctx.Theme().Warning
		}
		imageText(ctx, state, width).FontSize(12).TextColor(color).Tooltip(state + " · 最近心跳 " + stamp(device.LastSeen))
	})
}

func imageFingerprint(system fleet.System) string {
	return fmt.Sprintf("映像家族：%s\nV0：%s\n内容：%s", system.LineageID, system.V0SHA256, system.ContentSHA256)
}

func (app *desktop) imagePage(ctx *ui.Context, width float32) {
	panel := &app.images
	if panel.group == "" {
		panel.group = "全部分组"
	}
	planning := panel.source.device.ID != 0
	consoleCard(ctx).Padding(14).Gap(8).Children(func() {
		ui.Row(ctx).Gap(10).AlignItems(ui.Center).Children(func() {
			if planning {
				kit.Title(ctx, "同传计划预检")
				if kit.Button(ctx, "更换源").Height(31).Disabled(app.busy).Clicked() {
					*panel = imagePanel{query: panel.query, group: panel.group}
					planning = false
				}
				if ui.Checkbox(ctx, &panel.selectedOnly, "仅看已选").Changed() {
					panel.targets.ScrollTo(0, ui.Start)
				}
			} else {
				kit.Title(ctx, "映像清单")
				if ui.TextInput(ctx.Key("alias"), &panel.query).Label("筛选别名").Placeholder("按映像别名筛选").Width(205).Height(32).Changed() {
					panel.list.ScrollTo(0, ui.Start)
				}
			}
			groups := append([]string{"全部分组"}, sortedGroups(app.data.Terminals)...)
			if ui.Select(ctx.Key("image-group"), &panel.group, groups).Width(135).Height(32).Changed() {
				clear(panel.selected)
				panel.selectedOnly = false
				panel.list.ScrollTo(0, ui.Start)
				panel.targets.ScrollTo(0, ui.Start)
			}
			ui.Spacer(ctx)
			kit.Muted(ctx, "最近同步  "+stamp(app.synced)).SingleLine()
		})
		if planning {
			entry := panel.source
			ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(ctx, "源系统").Bold().TextColor(ctx.Theme().Accent)
				value := fmt.Sprintf("#%d %s · %s", entry.device.ID, nameOf(entry.device), systemInfo(entry.system))
				imageText(ctx, value, 0).Tooltip(value + "\n" + imageFingerprint(entry.system))
				if entry.device.LANStatus != "" {
					imageText(ctx, entry.device.LANStatus, 165).TextColor(ctx.Theme().Accent)
				}
			})
		} else {
			kit.Muted(ctx, "选择在线 CloudOS 上可核验的源系统，再按设备比对。离线设备显示上次心跳的缓存。")
		}
	})
	if !planning {
		app.imageInventory(ctx, width)
		return
	}
	plan := panel.plan(app.data)
	app.imageTargets(ctx, width, plan)
	consoleCard(ctx).Padding(12).Gap(6).Children(func() {
		ui.Row(ctx).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Textf(ctx, "已选 %d 台 · 可请求重启 %d 台", plan.selected, len(plan.ready)).Bold()
			ui.Spacer(ctx)
			if kit.Button(ctx, "清空选择").Height(32).Disabled(app.busy || plan.selected == 0).Clicked() {
				clear(panel.selected)
				panel.selectedOnly = false
			}
			if kit.Button(ctx, "准备目标机").Height(32).Disabled(app.busy || app.client == nil || app.syncError != "" || len(plan.ready) == 0).Clicked() {
				app.prepareImages(plan)
			}
			_, issue := app.lanRequest()
			button := kit.Primary(ctx, "准备同传角色").Height(32).Disabled(issue != nil || app.busy)
			if issue != nil {
				button.Tooltip(issue.Error())
			}
			if button.Clicked() {
				app.previewLAN(ctx)
			}
		})
		ui.Text(ctx, preparationNotice).FontSize(13).TextColor(ctx.Theme().Warning)
		kit.Muted(ctx, "先让目标机返回 CloudOS，再预检同传角色。")
	})
}

func (app *desktop) imageInventory(ctx *ui.Context, width float32) {
	panel := &app.images
	rows := panel.inventory(app.data.Terminals)
	deviceWidth, systemWidth := min(200, width*0.18), min(235, width*0.2)
	consoleCard(ctx).Padding(12).Gap(6).Grow(1).MinHeight(0).Children(func() {
		ui.Row(ctx).Gap(10).PaddingX(6).Height(36).AlignItems(ui.Center).Background(ui.Hex("#F7F8FA")).Radius(3).Children(func() {
			imageText(ctx, "设备 / 分组 · 环境", deviceWidth).Bold()
			imageText(ctx, "别名 / 实例", systemWidth).Bold()
			imageText(ctx, "修订 / 模式", 103).Bold()
			imageText(ctx, "阻塞信息 / 同传进度", 0).Bold()
			imageText(ctx, "操作", 78).Bold()
		})
		if len(rows) == 0 {
			kit.Muted(ctx, "没有符合筛选条件的映像。请核对分组、别名或设备上报状态。")
			return
		}
		panel.list.Key = func(index int) any { return fmt.Sprintf("%d:%s", rows[index].device.ID, rows[index].system.ID) }
		ui.List(ctx.Key("inventory"), &panel.list, len(rows), func(index int) {
			entry := rows[index]
			system, issue := entry.system, entry.sourceIssue()
			ui.Row(ctx).Height(58).PaddingX(6).Gap(10).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(ctx.Theme().Border).Children(func() {
				imageDevice(ctx, entry.device, deviceWidth)
				ui.Column(ctx).Width(systemWidth).Gap(3).Children(func() {
					imageText(ctx, system.Alias, systemWidth).Bold().Tooltip(systemInfo(system))
					imageText(ctx, strings.TrimSpace(environment(system.OS)+" "+system.ID), systemWidth).TextColor(ctx.Theme().TextMuted)
				})
				ui.Column(ctx).Width(103).Gap(3).Children(func() {
					imageText(ctx, system.Revision, 103).Tooltip(imageFingerprint(system))
					imageText(ctx, modeName(system.Mode), 103).TextColor(ctx.Theme().TextMuted)
				})
				ui.Column(ctx).Grow(1).MinWidth(0).Gap(3).Children(func() {
					label, color := issue, ctx.Theme().TextMuted
					if issue == "" {
						label, color = "可作为源", ctx.Theme().Success
					} else if system.BlockedReason != "" {
						color = ctx.Theme().Danger
					}
					ui.Text(ctx, label).SingleLine().FontSize(13).Tooltip(label).TextColor(color)
					if entry.device.LANStatus != "" {
						kit.Muted(ctx, entry.device.LANStatus).SingleLine().Tooltip(entry.device.LANStatus)
					}
				})
				if kit.Button(ctx, "设为源").Width(78).Height(30).Disabled(issue != "" || app.busy || app.syncError != "").Clicked() {
					panel.choose(entry)
					ctx.Invalidate()
				}
			})
		}).Grow(1)
	})
}

func (plan imagePlan) statistics(ctx *ui.Context) {
	var groups []string
	for group := range plan.groups {
		groups = append(groups, group)
	}
	slices.Sort(groups)
	if len(groups) == 0 {
		kit.Muted(ctx, "逐项勾选目标查看分组统计。离线、冲突、未知和较新版本不会自动处理。")
		return
	}
	ui.Scroll(ctx.Key("image-stats")).Height(float32(min(len(groups), 3) * 23)).Gap(3).Children(func() {
		for _, group := range groups {
			stats := plan.groups[group]
			parts := []string{fmt.Sprintf("%s · %d 台", group, stats.selected)}
			for _, state := range []string{"current", "incremental", "full", "conflict", "unknown", "newer"} {
				if count := stats.states[state]; count > 0 {
					parts = append(parts, fmt.Sprintf("%s %d", imageStates[state], count))
				}
			}
			parts = append(parts, fmt.Sprintf("离线 %d · 已在 CloudOS %d · 可重启 %d", stats.offline, stats.inCloud, stats.ready))
			line := strings.Join(parts, "   ")
			ui.Text(ctx, line).SingleLine().FontSize(13).Tooltip(line)
		}
	})
}

func (app *desktop) imageTargets(ctx *ui.Context, width float32, plan imagePlan) {
	panel := &app.images
	deviceWidth := min(188, width*0.17)
	consoleCard(ctx).Padding(12).Gap(6).Grow(1).MinHeight(0).Children(func() {
		plan.statistics(ctx)
		ui.Row(ctx).Gap(10).PaddingX(6).Height(31).AlignItems(ui.Center).Background(ui.Hex("#F5F7FA")).Children(func() {
			imageText(ctx, "目标机 / 环境", deviceWidth+37).Bold()
			imageText(ctx, "映像差异", 117).Bold()
			imageText(ctx, "准备预检 / 同传进度", 0).Bold()
		})
		if len(plan.rows) == 0 {
			kit.Muted(ctx, "当前范围没有目标设备。请检查分组或已选条件。")
			return
		}
		panel.targets.Key = func(index int) any { return plan.rows[index].device.ID }
		ui.List(ctx.Key("targets"), &panel.targets, len(plan.rows), func(index int) {
			row := plan.rows[index]
			device, diff := row.device, row.diff
			selected := panel.selected[device.ID]
			line := ui.Row(ctx).Height(60).Gap(10).AlignItems(ui.Center).PaddingX(6).BorderWidth(0, 0, 1, 0).BorderColor(ctx.Theme().Border)
			if selected {
				line.Background(ui.Hex("#F0F5FF"))
			}
			line.Children(func() {
				if ui.Checkbox(ctx, &selected, "").Label("选择目标 " + nameOf(device)).Width(27).Disabled(app.busy).Changed() {
					panel.selected[device.ID] = selected
					ctx.Invalidate()
				}
				imageDevice(ctx, device, deviceWidth)
				ui.Column(ctx).Width(117).Gap(3).Children(func() {
					state, color := imageStates[diff.State], ctx.Theme().Warning
					switch diff.State {
					case "current":
						color = ctx.Theme().Success
					case "incremental":
						state, color = fmt.Sprintf("增量 · 落后 %d 版", diff.Behind), ctx.Theme().Accent
					case "conflict":
						color = ctx.Theme().Danger
					}
					imageText(ctx, state, 117).Bold().TextColor(color).Tooltip(diff.Reason)
					imageText(ctx, diff.Target.Revision, 117).Tooltip(systemInfo(diff.Target) + "\n" + imageFingerprint(diff.Target))
				})
				ui.Column(ctx).Grow(1).MinWidth(0).Gap(3).Children(func() {
					text := row.check.stage + " · " + row.check.reason
					if row.check.reason != diff.Reason {
						text += " · " + diff.Reason
					}
					ui.Text(ctx, text).FontSize(13).SingleLine().Tooltip(text)
					if device.LANStatus != "" {
						kit.Muted(ctx, device.LANStatus).SingleLine().Tooltip(device.LANStatus)
					}
				})
			})
		}).Grow(1)
	})
}

package main

import (
	"cmp"
	"fmt"
	"runtime"
	"strings"
	"time"

	"clouddesktop/desktop-ui"
	"github.com/egoist/mygo/ui"
)

func outline(path string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="` + path + `"/></svg>`))
}

var icons = map[string]*ui.SVG{
	"设备概览": outline("M3 3h7v9H3z M14 3h7v5h-7z M3 16h7v5H3z M14 12h7v9h-7z"),
	"连接信息": outline("M3 3h18v12H3z M12 15v5 M7 20h10"),
	"性能监控": outline("M2 12h5l3-9 4 18 3-9h5"),
	"硬件清单": outline("M5 5h14v14H5z M9 9h6v6H9z M9 2v3 M15 2v3 M9 19v3 M15 19v3 M2 9h3 M2 15h3 M19 9h3 M19 15h3"),
	"任务记录": outline("M4 4h16v17H4z M9 2h6v4H9z M8 13l3 3 5-6"),
	"通知中心": outline("M4 17h16l-2-4V9a6 6 0 0 0-12 0v4z M10 20q2 3 4 0"),
	"远程协助": outline("M3 14v-3a9 9 0 0 1 18 0v6q0 4-5 4h-4 M3 11h4v6H3z M17 11h4v6h-4z"),
	"终端设置": outline("M3 7h4 M11 7h10 M3 17h10 M17 17h4 M7 4h4v6H7z M13 14h4v6h-4z"),
	"服务诊断": outline("M12 2l8 3v6q0 7-8 11-8-4-8-11V5z M8 11l3 3 5-6"),
	"运行日志": outline("M5 3h10l4 4v14H5z M9 9h3 M9 13h6 M9 17h6"),
	"关于":   outline("M12 3a9 9 0 1 0 0 18a9 9 0 1 0 0-18 M12 11v5 M12 7v1"),
}

func (state *desktop) view(ctx *ui.Context) {
	theme := desktopui.Apply(ctx)
	if state.page == "" {
		state.page = "设备概览"
	}
	ui.Row(ctx).Fill().Background(theme.Background).AlignItems(ui.Stretch).Children(func() {
		ui.Column(ctx).Width(196).Background(theme.Surface).BorderEndWidth(1).BorderColor(theme.Border).Children(func() {
			ui.Row(ctx).Padding(22, 18, 12, 18).Gap(10).Children(func() {
				ui.Box(ctx).Size(36, 36).Radius(10).Background(theme.Accent).Center().Children(func() {
					ui.Icon(ctx, icons["连接信息"]).FontSize(24).TextColor(theme.Surface)
				})
				ui.Column(ctx).Gap(1).Children(func() {
					desktopui.Title(ctx, "Guestool")
					desktopui.Muted(ctx, "终端助手").FontSize(12)
				})
			})
			ui.Sidebar(ctx, &state.page, func() {
				section := func(title string, pages ...string) {
					ui.SidebarSection(ctx, title, nil, func() {
						for _, page := range pages {
							item := ui.SidebarItem(ctx, page, icons[page], page).Height(35).Gap(11)
							if page == "远程协助" && state.pending() > 0 {
								item.Children(func() { ui.Badge(ctx, fmt.Sprint(state.pending())) })
							}
						}
					})
				}
				section("我的设备", "设备概览", "连接信息", "性能监控", "硬件清单")
				section("管理与协作", "任务记录", "通知中心", "远程协助")
				section("系统", "终端设置", "服务诊断", "运行日志", "关于")
			}).Grow(1).Shrink(1).FillWidth().Padding(10, 12)
		})
		ui.Column(ctx).Grow(1).MinWidth(0).Children(func() {
			ui.Row(ctx).Padding(18, 24).Gap(14).Children(func() {
				desktopui.Title(ctx, state.page).FontSize(23)
				ui.Spacer(ctx)
				if !state.updated.IsZero() {
					desktopui.Muted(ctx, "上次更新  "+state.updated.Format("15:04:05"))
				}
				if desktopui.Button(ctx.Key("refresh"), "刷新").Disabled(state.refreshing || state.busy).Clicked() {
					state.refresh()
				}
			})
			if state.problem != nil {
				message := "无法连接本地服务，请在服务诊断中检查运行状态。"
				if !state.updated.IsZero() {
					message = "本地服务连接中断，当前显示上次同步的数据。"
				}
				banner(ctx, message, theme.Warning)
			}
			if state.feedback != "" {
				tint := theme.Success
				if state.failed {
					tint = theme.Danger
				}
				ui.Row(ctx).Padding(0, 24, 10, 24).Gap(10).Children(func() {
					ui.Text(ctx, state.feedback).Grow(1).TextColor(tint)
					if desktopui.Button(ctx, "关闭提示").Clicked() {
						state.feedback = ""
					}
				})
			}
			ui.Scroll(ctx.Key(state.page)).Grow(1).Padding(0, 24, 24, 24).Gap(14).Children(func() {
				state.content(ctx)
			})
		})
	})
}

func banner(ctx *ui.Context, message string, tint ui.Color) {
	ui.Row(ctx).Margin(0, 24, 12, 24).Padding(12).Radius(8).Background(tint.Alpha(.09)).Children(func() {
		ui.Text(ctx, message).Grow(1).TextColor(tint)
	})
}

func heading(ctx *ui.Context, text string) {
	ui.Text(ctx, text).FontSize(16).Bold()
}

func fields(ctx *ui.Context, title string, rows ...[2]string) {
	desktopui.Card(ctx).Gap(14).Children(func() {
		heading(ctx, title)
		ui.Divider(ctx)
		for _, row := range rows {
			ui.Row(ctx).Gap(12).Children(func() {
				desktopui.Muted(ctx, row[0]).Width(116)
				ui.Text(ctx, cmp.Or(row[1], "—")).Grow(1).Selectable()
			})
		}
	})
}

func when(condition bool, yes, no string) string {
	if condition {
		return yes
	}
	return no
}

func date(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	return value.Local().Format("2006-01-02 15:04:05")
}

func capacity(value uint64) string {
	if value == 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f GiB", float64(value)/(1<<30))
}

func (state *desktop) content(ctx *ui.Context) {
	if state.advanced && state.page != "终端设置" {
		state.hideAdvanced()
	}
	terminal := state.snapshot.Terminal
	device, metrics := terminal.Inventory, terminal.Metrics
	if state.updated.IsZero() && state.page != "服务诊断" && state.page != "关于" && state.page != "终端设置" {
		desktopui.Card(ctx).Padding(32).Gap(16).Children(func() {
			heading(ctx, when(state.problem == nil, "正在连接本地服务…", "暂时无法读取设备信息"))
			desktopui.Muted(ctx, "Guestool 通过本机服务读取状态。服务恢复后，此页面会自动更新。")
			if desktopui.Primary(ctx, "检查服务").AlignSelf(ui.Start).Clicked() {
				state.page = "服务诊断"
			}
		})
		return
	}
	switch state.page {
	case "设备概览":
		if terminal.ID == 0 && !terminal.Online && state.connected() {
			banner(ctx, when(terminal.LANStatus != "", "自动接入需要管理员在管理端批准本机，批准后将自动连接。", "尚未绑定，请联系管理员检查终端设置。"), ctx.Theme().Warning)
		}
		state.overview(ctx)
	case "连接信息":
		fields(ctx, "管理连接", [2]string{"连接状态", state.connectionLabel()}, [2]string{"最近心跳", date(terminal.LastSeen)},
			[2]string{"终端编号", when(terminal.ID > 0, fmt.Sprint(terminal.ID), "未注册")}, [2]string{"终端分组", terminal.Group},
			[2]string{"最近错误", state.snapshot.LastError})
		fields(ctx, "网络标识", [2]string{"主机名", device.Hostname}, [2]string{"IP 地址", device.IP}, [2]string{"MAC 地址", device.MAC})
	case "性能监控":
		state.meters(ctx)
		up := metrics.UptimeSeconds
		fields(ctx, "运行状态", [2]string{"持续运行", fmt.Sprintf("%d 天 %d 小时 %d 分钟", up/86400, up/3600%24, up/60%60)},
			[2]string{"登录状态", when(metrics.LoggedIn, "已登录", "未登录")},
			[2]string{"接收速率", fmt.Sprintf("%.1f KiB/s", float64(metrics.RXBytesPerSec)/1024)},
			[2]string{"发送速率", fmt.Sprintf("%.1f KiB/s", float64(metrics.TXBytesPerSec)/1024)},
			[2]string{"可用磁盘", fmt.Sprintf("%.1f GiB", float64(metrics.DiskFreeBytes)/(1<<30))})
	case "硬件清单":
		fields(ctx, "计算与存储", [2]string{"处理器", device.CPU}, [2]string{"核心数", when(device.Cores > 0, fmt.Sprint(device.Cores), "—")},
			[2]string{"内存容量", capacity(device.MemoryBytes)}, [2]string{"磁盘容量", capacity(device.DiskBytes)}, [2]string{"主板", device.Board})
		fields(ctx, "显示与系统", [2]string{"图形处理器", device.GPU}, [2]string{"分辨率", device.Resolution},
			[2]string{"操作系统", strings.TrimSpace(device.OS + " " + device.Version)})
	case "任务记录", "通知中心", "远程协助":
		state.tasks(ctx)
	case "终端设置":
		state.settings(ctx)
	case "服务诊断":
		state.diagnostics(ctx)
	case "运行日志":
		state.logs(ctx)
	case "关于":
		fields(ctx, "Guestool Desktop", [2]string{"应用用途", "查看终端状态、接收管理通知与处理有人值守的协助请求。"},
			[2]string{"服务版本", device.AgentVersion}, [2]string{"运行平台", runtime.GOOS + " / " + runtime.GOARCH},
			[2]string{"界面框架", "MyGo 0.9.2  ·  原生桌面"}, [2]string{"运行环境", runtime.Version()})
		fields(ctx, "隐私与退出", [2]string{"远程协助", "仅在你接受后打开本机工具。Guestool 不采集屏幕，不控制键鼠。"},
			[2]string{"系统托盘", when(state.tray, "关闭窗口后保留托盘图标。通过托盘菜单退出应用。", "托盘不可用，关闭窗口将退出应用。")},
			[2]string{"后台服务", "退出桌面应用不会停止已安装的本地服务。"})
	}
}

func (state *desktop) meters(ctx *ui.Context) {
	metrics := state.snapshot.Terminal.Metrics
	theme := ctx.Theme()
	ui.Row(ctx).Gap(12).Children(func() {
		for _, item := range []struct {
			label string
			value float64
			color ui.Color
		}{{"处理器", metrics.CPUPercent, theme.Accent}, {"内存", metrics.MemoryPercent, theme.Success}, {"磁盘", metrics.DiskPercent, ui.Hex("#7252C7")}} {
			desktopui.Card(ctx).Grow(1).Children(func() {
				desktopui.Muted(ctx, item.label+"使用率")
				ui.Textf(ctx, "%.1f%%", item.value).FontSize(25).Bold()
				ui.Meter(ctx, min(100, max(0, item.value)), 0, 100, &ui.MeterLevels{NormalColor: item.color, Warning: 85, Critical: 95}).Label(item.label).Height(6)
			})
		}
	})
}

func (state *desktop) overview(ctx *ui.Context) {
	terminal, theme := state.snapshot.Terminal, ctx.Theme()
	device := terminal.Inventory
	desktopui.Card(ctx).Padding(20).Gap(16).Children(func() {
		ui.Row(ctx).Gap(14).Children(func() {
			ui.Box(ctx).Size(50, 50).Center().Background(theme.SurfaceHover).Radius(12).Children(func() {
				ui.Icon(ctx, icons["连接信息"]).FontSize(30).TextColor(theme.Accent)
			})
			ui.Column(ctx).Grow(1).Gap(5).Children(func() {
				desktopui.Title(ctx, cmp.Or(terminal.Name, device.Hostname, "本机")).SingleLine()
				desktopui.Muted(ctx, cmp.Or(device.OS, runtime.GOOS)+"    /    "+cmp.Or(device.IP, "暂无 IP 地址")).SingleLine()
			})
			color := theme.Warning
			if state.online() {
				color = theme.Success
			}
			ui.Box(ctx).Padding(6, 12).Radius(16).Background(color.Alpha(.10)).Children(func() {
				ui.Text(ctx, state.connectionLabel()).FontSize(13).TextColor(color).Bold()
			})
		})
		ui.Divider(ctx)
		ui.Row(ctx).Gap(12).Children(func() {
			desktopui.Muted(ctx, "最近心跳")
			ui.Text(ctx, date(terminal.LastSeen)).Grow(1).SingleLine()
			if desktopui.Button(ctx, "查看连接").Clicked() {
				state.page = "连接信息"
			}
		})
	})
	state.meters(ctx)
	desktopui.Card(ctx).Gap(14).Children(func() {
		for _, row := range [][3]string{
			{"远程协助", when(state.pending() > 0, fmt.Sprintf("%d 项协助请求需要查看", state.pending()), "暂无待处理的协助请求"), "查看协助"},
			{"通知中心", state.latestNotice(), "查看通知"},
		} {
			ui.Row(ctx).Gap(12).Children(func() {
				ui.Icon(ctx, icons[row[0]]).FontSize(20).TextColor(theme.Accent)
				ui.Text(ctx, row[0]).Bold()
				desktopui.Muted(ctx, row[1]).Grow(1).SingleLine()
				if desktopui.Button(ctx, row[2]).Clicked() {
					state.page = row[0]
				}
			})
		}
	})
	desktopui.Card(ctx).Gap(12).Children(func() {
		ui.Row(ctx).Children(func() {
			heading(ctx, "最近任务")
			ui.Spacer(ctx)
			if desktopui.Button(ctx, "全部任务").Clicked() {
				state.page = "任务记录"
			}
		})
		tasks := state.snapshot.Tasks
		if len(tasks) == 0 {
			desktopui.Muted(ctx, "尚无任务记录")
		}
		for _, task := range tasks[:min(3, len(tasks))] {
			ui.Row(ctx).Gap(16).Children(func() {
				desktopui.Muted(ctx, fmt.Sprintf("#%d", task.ID)).Width(74).SingleLine()
				ui.Text(ctx, cmp.Or(taskTitles[task.Type], task.Type)).Grow(1).SingleLine()
				ui.Text(ctx, taskLabel(task)).TextColor(theme.Accent)
				desktopui.Muted(ctx, date(task.UpdatedAt)).Width(150)
			})
		}
	})
}

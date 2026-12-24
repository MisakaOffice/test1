package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"clouddesktop/cluster/desktop/netboot"
	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/discovery"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type networkTools struct {
	open                                 bool
	mode, choice, path, problem, message string
	links                                []netboot.Link
	peers                                []discovery.Peer
	server                               *netboot.Session
	rows                                 []netboot.Row
	list                                 ui.ListState
}

func (panel *networkTools) link() netboot.Link {
	for _, link := range panel.links {
		if link.String() == panel.choice {
			return link
		}
	}
	return netboot.Link{}
}

func (panel *networkTools) canStart() bool {
	return panel.server == nil && panel.link().Index > 0 && strings.EqualFold(filepath.Ext(panel.path), ".iso")
}

func (panel *networkTools) show(mode string) {
	panel.mode, panel.open, panel.message = mode, true, ""
	panel.list = ui.ListState{}
	if panel.server == nil {
		panel.refreshLinks()
	}
}

func (panel *networkTools) refreshLinks() {
	links, err := netboot.Links()
	panel.links = links
	panel.problem = ""
	if err != nil {
		panel.problem = err.Error()
	} else if len(links) == 0 {
		panel.problem = "没有可用的 IPv4 网卡，请连接部署网络后刷新。"
	}
	if panel.link().Index == 0 {
		panel.choice = "请选择本机网卡"
		panel.peers, panel.rows = nil, nil
		if len(links) == 1 {
			panel.choice = links[0].String()
		}
	}
}

func (panel *networkTools) poll(ctx *ui.Context) {
	if panel.server == nil {
		return
	}
	if err := panel.server.Failure(); err != nil {
		panel.problem = "PXE 已停止：" + err.Error()
		panel.rows = panel.server.Rows()
		panel.server = nil
		panel.open, panel.mode = true, "deploy"
		return
	}
	ctx.After(time.Second)
}

func (panel *networkTools) chooseISO(ctx *ui.Context, app *desktop) {
	app.run(ctx, func(context.Context) func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择 CloudOS Live ISO", Filters: []mygo.FileFilter{{Name: "CloudOS Live ISO", Extensions: []string{"iso"}}}})
		return func() {
			if err != nil {
				panel.problem = err.Error()
			} else if len(paths) == 1 {
				panel.path, panel.problem, panel.message = paths[0], "", ""
				panel.rows = nil
			}
		}
	})
}

func (panel *networkTools) activate(ctx *ui.Context, app *desktop) {
	link, path, mode, server := panel.link(), panel.path, panel.mode, panel.server
	panel.problem, panel.message = "", ""
	if mode == "discover" {
		panel.peers = nil
		app.run(ctx, func(request context.Context) func() {
			peers, err := discovery.Discover(request, link.Index, link.Prefix)
			return func() {
				if err != nil {
					panel.problem = "发现失败：" + err.Error()
					return
				}
				panel.peers = peers
				panel.message = fmt.Sprintf("收到 %d 个响应", len(peers))
			}
		})
		return
	}
	if server != nil {
		app.run(ctx, func(context.Context) func() {
			server.Stop()
			return func() {
				panel.rows = server.Rows()
				panel.server = nil
				panel.message = "部署已停止，以下是上次记录"
			}
		})
		return
	}
	panel.rows = nil
	client, canEnroll := app.client.(interface {
		DeploymentPin(context.Context) (string, error)
		CompleteDeployment(context.Context, string, string, string) error
	})
	app.run(ctx, func(request context.Context) func() {
		var enrollment netboot.Enrollment
		if canEnroll {
			if pin, err := client.DeploymentPin(request); err == nil && link.Prefix.Addr().IsPrivate() {
				enrollment = netboot.Enrollment{Pin: pin, Complete: client.CompleteDeployment}
			}
		}
		started, err := netboot.StartEnrolled(app.ctx, link, path, enrollment)
		return func() {
			if err != nil {
				panel.problem = err.Error()
				return
			}
			panel.server = started
			if enrollment.Pin == "" {
				panel.message = "已启动部署，自动接入不可用，安装后请在管理端审批。"
			}
		}
	})
}

func (panel *networkTools) dialog(ctx *ui.Context, app *desktop) {
	ui.Modal(ctx.Key("network"), &panel.open, func() {
		deploy, running := panel.mode == "deploy", panel.server != nil
		width, height := ctx.Size()
		theme := ctx.Theme()
		dialogWidth := min(720, width-96)
		title, subtitle, action, icon, tone := "主动发现局域网终端", "在当前网段查找已开启发现的终端，发现结果不会自动接入。", "开始发现", "discover", "info"
		if deploy {
			title, subtitle, action, icon = "一键部署 CloudOS", "通过 PXE 网络启动把 CloudOS Live 安装介质下发到目标终端。", "开始部署", "deploy"
			if running {
				action = "停止部署"
			}
		}
		ui.Column(ctx).Width(dialogWidth).Gap(12).Children(func() {
			dialogHeader(ctx, icon, title, subtitle, tone)
			bodyHeight := float32(min(max(height-210, 300), 520))
			ui.Scroll(ctx).Width(dialogWidth).Height(bodyHeight).Gap(12).Children(func() {
				config := dialogCard(ctx)
				config.Gap(6)
				config.Children(func() {
					if deploy {
						ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
							dialogStepBadge(ctx, 1)
							ui.Text(ctx, "系统镜像").Bold().FontSize(13).TextColor(consoleText).Width(68)
							ui.TextInput(ctx.Key("iso"), &panel.path).Placeholder("请选择 CloudOS Live ISO").Label("ISO 路径").ReadOnly(true).
								MinWidth(0).Grow(1).Height(34).Tooltip(panel.path)
							if kit.Button(ctx, "选择 ISO").Height(34).PaddingX(14).Disabled(running || app.busy).Clicked() {
								panel.chooseISO(ctx, app)
							}
						})
						ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
							dialogStepBadge(ctx, 2)
							ui.Text(ctx, "部署网卡").Bold().FontSize(13).TextColor(consoleText).Width(68)
							options := make([]string, 0, len(panel.links))
							for _, link := range panel.links {
								options = append(options, link.String())
							}
							before := panel.choice
							ui.Select(ctx.Key("interfaces"), &panel.choice, options).MinWidth(0).Grow(1).Height(34).
								Disabled(running || app.busy || len(options) == 0).Tooltip(panel.choice)
							if panel.choice != before {
								panel.peers, panel.rows = nil, nil
								panel.problem, panel.message = "", ""
							}
							if kit.Button(ctx, "刷新网卡").Height(34).PaddingX(14).Disabled(running || app.busy).Clicked() {
								panel.refreshLinks()
							}
						})
						ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
							dialogBadge(ctx, "ProxyDHCP · 现有 DHCP 分配地址", "neutral")
							ui.Text(ctx, "仅向所选网段提供引导，安装前仍需在目标机确认。").FontSize(12).
								TextColor(consoleMuted).Grow(1).MinWidth(0).SingleLine().
								Tooltip("仅向所选网段提供引导，安装前仍需在目标机确认。")
						})
					} else {
						ui.Row(ctx).Gap(8).AlignItems(ui.Center).Children(func() {
							dialogStepBadge(ctx, 1)
							ui.Text(ctx, "发现网卡").Bold().FontSize(13).TextColor(consoleText).Width(68)
							options := make([]string, 0, len(panel.links))
							for _, link := range panel.links {
								options = append(options, link.String())
							}
							before := panel.choice
							ui.Select(ctx.Key("interfaces"), &panel.choice, options).MinWidth(0).Grow(1).Height(34).
								Disabled(app.busy || len(options) == 0).Tooltip(panel.choice)
							if panel.choice != before {
								panel.peers, panel.rows = nil, nil
								panel.problem, panel.message = "", ""
							}
							if kit.Button(ctx, "刷新网卡").Height(34).PaddingX(14).Disabled(app.busy).Clicked() {
								panel.refreshLinks()
							}
						})
					}
				})
				noticeText := "仅查找同网段开启发现的终端，不会自动接入。"
				if deploy {
					noticeText = "关闭弹窗不会停止部署；安装完成前请保持本机网络和管理端运行。"
				}
				dialogNotice(ctx, "info", noticeText)
				if deploy && running {
					panel.rows = panel.server.Rows()
				}
				count := len(panel.peers)
				if deploy {
					count = len(panel.rows)
				}
				tableHeightValue := float32(min(max(height-360, 130), 260))
				if deploy {
					tableHeightValue = float32(min(max(height-440, 120), 220))
				}
				if panel.problem != "" {
					tableHeightValue = max(90, tableHeightValue-50)
				}
				ui.Column(ctx).FillWidth().Background(theme.Surface).Border(1, dialogLine).Radius(6).Padding(12).Gap(8).Children(func() {
					ui.Row(ctx).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
						label := "发现结果"
						if deploy {
							label = "部署进度"
						}
						ui.Text(ctx, label).Bold().FontSize(13).TextColor(consoleText)
						countText := fmt.Sprintf("共 %d 台", count)
						if deploy {
							countText = fmt.Sprintf("已发现 %d 台", count)
						}
						dialogBadge(ctx, countText, "neutral")
						if deploy && running {
							dialogBadge(ctx, "PXE 运行中", "success")
						}
						ui.Spacer(ctx)
						if panel.message != "" && panel.problem == "" {
							ui.Text(ctx, panel.message).FontSize(12).TextColor(consoleMuted).SingleLine().Tooltip(panel.message)
						}
					})
					ui.Column(ctx).FillWidth().Height(tableHeightValue).Border(1, dialogLine).Radius(5).Background(ui.Hex("#FFFFFF")).Children(func() {
						ui.Row(ctx).PaddingX(10).Height(32).Background(dialogCardBg).AlignItems(ui.Center).Children(func() {
							ui.Text(ctx, "设备 IP").Width(126).FontSize(12).Bold().TextColor(consoleMuted)
							if deploy {
								ui.Text(ctx, "MAC 地址").Width(146).FontSize(12).Bold().TextColor(consoleMuted)
								ui.Text(ctx, "部署状态").FontSize(12).Bold().TextColor(consoleMuted).Grow(1)
								ui.Text(ctx, "进度").Width(104).FontSize(12).Bold().TextColor(consoleMuted).TextAlign(ui.End)
							} else {
								ui.Text(ctx, "设备名称").FontSize(12).Bold().TextColor(consoleMuted).Grow(1)
								ui.Text(ctx, "来源").Width(104).FontSize(12).Bold().TextColor(consoleMuted)
								ui.Text(ctx, "注册状态").Width(132).FontSize(12).Bold().TextColor(consoleMuted)
							}
						})
						if count == 0 {
							text := "点击「开始发现」查找终端"
							if deploy {
								text = "启动部署后，网络启动的设备会显示在这里"
								if running {
									text = "PXE 正在运行，等待终端网络启动…"
								}
							} else if panel.message != "" {
								text = "未收到响应，请检查终端发现设置和组播连通性"
							}
							ui.Column(ctx).Grow(1).Center().Gap(8).Children(func() {
								ui.Column(ctx).Size(48, 48).Radius(24).Background(dialogInfoBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
									ui.Icon(ctx, toolIcons[icon]).FontSize(22).TextColor(theme.Accent)
								})
								ui.Text(ctx, text).FontSize(13).TextColor(consoleMuted).TextAlign(ui.Center)
							})
							return
						}
						ui.List(ctx, &panel.list, count, func(index int) {
							ui.Row(ctx).PaddingX(10).Height(36).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(dialogLine).Children(func() {
								if deploy {
									row := panel.rows[index]
									ui.Text(ctx, row.IP).Width(126).FontSize(13).SingleLine()
									ui.Text(ctx, row.MAC).Width(146).FontSize(13).SingleLine()
									ui.Text(ctx, row.Stage).Grow(1).MinWidth(0).SingleLine().FontSize(13).Tooltip(row.Stage)
									if row.Progress > 0 {
										ui.Progress(ctx, float64(row.Progress)/100).Width(64)
										ui.Textf(ctx, "%d%%", row.Progress).Width(34).FontSize(12).TextAlign(ui.End)
									} else {
										ui.Text(ctx, "—").Width(98).FontSize(12).TextColor(consoleMuted).TextAlign(ui.End)
									}
								} else {
									peer := panel.peers[index]
									ui.Text(ctx, peer.IP).Width(126).FontSize(13).SingleLine()
									ui.Text(ctx, peer.Name).Grow(1).MinWidth(0).FontSize(13).SingleLine().Tooltip(peer.Name)
									ui.Text(ctx, peer.Kind).Width(104).FontSize(13).SingleLine()
									label, stateTone := "未匹配注册记录", "neutral"
									for _, device := range app.data.Terminals {
										if device.Inventory.IP == peer.IP {
											label, stateTone = "已有同 IP 注册记录", "warn"
											break
										}
									}
									ui.Row(ctx).Width(132).Children(func() {
										dialogBadge(ctx, label, stateTone)
									})
								}
							})
						}).Grow(1)
					})
				})
				if panel.problem != "" {
					dialogNotice(ctx, "danger", panel.problem)
				}
			})
			ui.Row(ctx).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				if deploy && running {
					ui.Box(ctx).Size(6, 6).Radius(3).Background(theme.Success)
					ui.Text(ctx, "运行中 · 关闭弹窗后继续部署").FontSize(13).TextColor(theme.Success)
				} else if panel.message != "" && panel.problem == "" {
					ui.Text(ctx, panel.message).FontSize(12).TextColor(consoleMuted).SingleLine().Tooltip(panel.message)
				}
				ui.Spacer(ctx)
				if kit.Button(ctx, "关闭").Height(34).PaddingX(16).Clicked() {
					panel.open = false
				}
				disabled := app.busy || panel.link().Index == 0 || deploy && !running && !panel.canStart()
				button := kit.Primary(ctx, action).Height(34).PaddingX(18).Disabled(disabled)
				if deploy && running {
					button.Background(theme.Danger)
				}
				if button.Clicked() {
					panel.activate(ctx, app)
				}
			})
		})
	})
}

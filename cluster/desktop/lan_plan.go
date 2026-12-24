package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type lanService interface {
	PlanLAN(context.Context, fleet.LANRequest) (fleet.LANPlan, error)
	PrepareLAN(context.Context, fleet.LANRequest) (fleet.LANPlan, error)
}

type lanReview struct {
	open, checked bool
	request       fleet.LANRequest
	plan          fleet.LANPlan
	issue         string
}

func (app *desktop) lanRequest() (fleet.LANRequest, error) {
	panel := &app.images
	var request fleet.LANRequest
	if _, ok := app.client.(lanService); !ok || app.syncError != "" {
		return request, errors.New("当前服务不可用或不支持同传预检")
	}
	if !panel.validSource(app.data.Terminals) {
		return request, errors.New("源系统已变化或不在线，请重新选择")
	}
	request.SourceID, request.InstanceID = panel.source.device.ID, panel.source.system.ID
	for _, device := range app.data.Terminals {
		if device.ID == request.SourceID || !panel.matches(device) || !panel.selected[device.ID] {
			continue
		}
		if !device.Online || device.InstanceID != "cloudos" || device.Inventory.OS != "cloudos" || !slices.Contains(device.Bindings, cloudBinding) {
			return request, errors.New("请先让所有选中的目标机进入已绑定的 CloudOS 并上线")
		}
		request.IDs = append(request.IDs, device.ID)
	}
	if len(request.IDs) == 0 || len(request.IDs) > 128 {
		return request, errors.New("请选择 1 至 128 台目标机")
	}
	return request, nil
}

func verifyLAN(request fleet.LANRequest, source fleet.System, plan fleet.LANPlan) error {
	if plan.Source != source || source.ID != request.InstanceID {
		return errors.New("服务端源实例、修订或指纹与所选映像不一致，请刷新清单")
	}
	if strings.TrimSpace(plan.Digest) == "" || request.Digest != "" && request.Digest != plan.Digest {
		return errors.New("同传预检摘要缺失或已变化")
	}
	expected := map[int64]string{request.SourceID: "sender"}
	for _, id := range request.IDs {
		if id <= 0 || expected[id] != "" {
			return errors.New("目标机范围无效")
		}
		expected[id] = "receiver"
	}
	var sender, receiver bool
	for _, row := range plan.Rows {
		if expected[row.ID] == "" || expected[row.ID] != row.Role || row.State != "ready" && row.State != "blocked" {
			return errors.New("服务端预检的设备、角色或状态与请求不符")
		}
		delete(expected, row.ID)
		if row.State == "ready" {
			if row.Role == "sender" {
				sender = true
			} else {
				receiver = true
			}
		}
	}
	if len(expected) != 0 || !sender || !receiver {
		return errors.New("预检不完整、源未就绪或没有就绪的接收端，不能提交")
	}
	return nil
}

func (app *desktop) previewLAN(ctx *ui.Context) {
	request, err := app.lanRequest()
	if err != nil || app.busy {
		return
	}
	client := app.client.(lanService)
	source := app.images.source.system
	app.problem, app.notice = "", ""
	app.run(ctx, func(call context.Context) func() {
		plan, err := client.PlanLAN(call, request)
		return func() {
			if err != nil {
				app.problem = "同传角色预检失败：" + err.Error()
				return
			}
			app.lan = lanReview{open: true, request: request, plan: plan}
			if err := verifyLAN(request, source, plan); err != nil {
				app.lan.issue = err.Error()
			}
		}
	})
}

func (app *desktop) submitLAN(ctx *ui.Context) {
	review := app.lan
	if app.busy || !review.open || !review.checked || review.issue != "" {
		return
	}
	request, err := app.lanRequest()
	if err != nil || request.SourceID != review.request.SourceID || request.InstanceID != review.request.InstanceID || !slices.Equal(request.IDs, review.request.IDs) {
		app.lan.issue = "所选源或目标状态已变化，请返回重新预检"
		return
	}
	if err := verifyLAN(request, app.images.source.system, review.plan); err != nil {
		app.lan.issue = err.Error()
		return
	}
	request.Digest = review.plan.Digest
	client := app.client.(lanService)
	app.lan = lanReview{}
	app.run(ctx, func(call context.Context) func() {
		result, err := client.PrepareLAN(call, request)
		return func() {
			app.next = time.Now()
			if err != nil {
				app.problem = "角色准备请求未确认，请先核对任务中心，勿重复提交：" + err.Error()
				return
			}
			if result.Batch == "" || verifyLAN(request, review.plan.Source, result) != nil || !slices.Equal(result.Rows, review.plan.Rows) {
				app.problem = "角色准备回执与预检不一致，请先核对任务中心，勿重复提交"
				return
			}
			app.notice = "已提交同传角色准备 · 批次 " + result.Batch + " · 未开始传输，未授权写盘。请在任务中心核对回执。"
			clear(app.images.selected)
			app.images.selectedOnly = false
		}
	})
}

func (app *desktop) lanDialog(ctx *ui.Context) {
	review := &app.lan
	if !review.open {
		return
	}
	ui.Modal(ctx.Key("lan-review"), &review.open, func() {
		width, _ := ctx.Size()
		dialogWidth := min(720, width-96)
		readyCount, blockedCount := 0, 0
		for _, row := range review.plan.Rows {
			if row.State == "ready" {
				readyCount++
			} else {
				blockedCount++
			}
		}
		ui.Column(ctx).Width(dialogWidth).Gap(12).Children(func() {
			dialogHeader(ctx, "enter_cloudos", "准备同传角色", "服务端已完成二次预检，确认后仅进入等待状态。", "info")
			dialogNotice(ctx, "warn", "仅准备角色：不发邀请、不开始传输、不写盘；接收端仍需在本机确认。")
			names := make(map[int64]string)
			for _, device := range app.data.Terminals {
				names[device.ID] = nameOf(device)
			}
			rowsHeight := float32(min(max(len(review.plan.Rows)*38, 38), 240))
			ui.Column(ctx).FillWidth().Background(ctx.Theme().Surface).Border(1, dialogLine).Radius(6).Padding(12).Gap(8).Children(func() {
				ui.Row(ctx).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(ctx, "预检结果").Bold().FontSize(13).TextColor(consoleText)
					dialogBadge(ctx, fmt.Sprintf("就绪 %d", readyCount), "success")
					if blockedCount > 0 {
						dialogBadge(ctx, fmt.Sprintf("阻止 %d", blockedCount), "danger")
					}
					ui.Spacer(ctx)
					source := "源 · " + systemInfo(review.plan.Source)
					ui.Text(ctx, source).FontSize(12).TextColor(consoleMuted).SingleLine().MinWidth(0).
						Tooltip(source + "\n" + imageFingerprint(review.plan.Source))
				})
				ui.Column(ctx).FillWidth().Border(1, dialogLine).Radius(5).Background(ui.Hex("#FFFFFF")).Children(func() {
					ui.Row(ctx).Height(30).PaddingX(10).Background(dialogCardBg).AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Text(ctx, "设备").Width(180).FontSize(12).Bold().TextColor(consoleMuted)
						ui.Text(ctx, "角色").Width(76).FontSize(12).Bold().TextColor(consoleMuted)
						ui.Text(ctx, "状态").Width(66).FontSize(12).Bold().TextColor(consoleMuted)
						ui.Text(ctx, "说明 / 阻塞原因").FontSize(12).Bold().TextColor(consoleMuted).Grow(1)
					})
					ui.Scroll(ctx.Key("lan-rows")).Height(rowsHeight).Children(func() {
						for _, row := range review.plan.Rows {
							role, roleTone := "接收端", "neutral"
							if row.Role == "sender" {
								role, roleTone = "发送端", "info"
							}
							state, stateTone := "阻止", "danger"
							reason := row.Reason
							if row.State == "ready" {
								state, stateTone = "就绪", "success"
								if reason == "" {
									reason = "预检通过，等待本机确认"
								}
							}
							ui.Row(ctx).Height(38).PaddingX(10).Gap(8).AlignItems(ui.Center).
								BorderWidth(0, 0, 1, 0).BorderColor(dialogLine).Children(func() {
								ui.Textf(ctx, "#%d %s", row.ID, names[row.ID]).Width(180).FontSize(13).SingleLine().
									Tooltip(fmt.Sprintf("#%d %s", row.ID, names[row.ID]))
								ui.Row(ctx).Width(76).Children(func() { dialogBadge(ctx, role, roleTone) })
								ui.Row(ctx).Width(66).Children(func() { dialogBadge(ctx, state, stateTone) })
								ui.Text(ctx, reason).Grow(1).MinWidth(0).FontSize(13).TextColor(consoleText).MaxLines(2).Tooltip(reason)
							})
						}
					})
				})
			})
			if review.issue != "" {
				dialogNotice(ctx, "danger", review.issue)
			}
			ui.Row(ctx).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Checkbox(ctx, &review.checked, "我已核对源映像和接收端，仅准备角色").Disabled(review.issue != "")
			})
			back, submit := dialogFooter(ctx, "返回", "确认准备角色", !review.checked || review.issue != "" || app.busy, false)
			if back {
				review.open = false
			}
			if submit {
				app.submitLAN(ctx)
			}
		})
	})
	if !review.open {
		app.lan = lanReview{}
	}
}

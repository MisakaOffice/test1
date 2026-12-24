package main

import (
	"fmt"

	kit "clouddesktop/desktop-ui"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

var (
	dialogLine        = ui.Hex("#E6E9EF")
	dialogCardBg      = ui.Hex("#F7F8FA")
	dialogInfoBg      = ui.Hex("#F2F7FF")
	dialogInfoFg      = ui.Hex("#1557C0")
	dialogWarnBg      = ui.Hex("#FFF8E8")
	dialogWarnFg      = ui.Hex("#8A5600")
	dialogWarnLine    = ui.Hex("#E59A1A")
	dialogDangerBg    = ui.Hex("#FFF3F3")
	dialogDangerFg    = ui.Hex("#B42318")
	dialogDangerLine  = ui.Hex("#E5484D")
	dialogSuccessBg   = ui.Hex("#EFFAF6")
	dialogSuccessFg   = ui.Hex("#11865F")
	dialogSuccessLine = ui.Hex("#17AF80")
	dialogNeutralBg   = ui.Hex("#F1F3F6")
	dialogNeutralFg   = ui.Hex("#5D6470")
	dialogNeutralLine = ui.Hex("#B4BAC0")
)

func dialogTone(tone string) (fg, bg, line ui.Color) {
	switch tone {
	case "warn":
		return dialogWarnFg, dialogWarnBg, dialogWarnLine
	case "danger":
		return dialogDangerFg, dialogDangerBg, dialogDangerLine
	case "success":
		return dialogSuccessFg, dialogSuccessBg, dialogSuccessLine
	case "neutral":
		return dialogNeutralFg, dialogNeutralBg, dialogNeutralLine
	default:
		return dialogInfoFg, dialogInfoBg, consoleAccent
	}
}

func dialogHeader(ctx *ui.Context, icon, title, subtitle, tone string) {
	fg, bg, _ := dialogTone(tone)
	if icon == "" {
		icon = "details"
	}
	ui.Row(ctx).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Column(ctx).Size(38, 38).Radius(8).Background(bg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Icon(ctx, toolIcons[icon]).FontSize(20).TextColor(fg)
		})
		ui.Column(ctx).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(ctx, title).Bold().FontSize(17).TextColor(consoleText).SingleLine().Tooltip(title)
			if subtitle != "" {
				ui.Text(ctx, subtitle).FontSize(12).TextColor(consoleMuted).MaxLines(2).Tooltip(subtitle)
			}
		})
	})
}

func dialogNotice(ctx *ui.Context, tone, text string) {
	fg, bg, line := dialogTone(tone)
	ui.Row(ctx).FillWidth().AlignItems(ui.Center).Gap(8).Padding(9, 12).Background(bg).
		BorderWidth(0, 0, 0, 3).BorderColor(line).Radius(4).Children(func() {
		ui.Text(ctx, text).FontSize(13).TextColor(fg).Grow(1).MinWidth(0).MaxLines(3).Tooltip(text)
	})
}

func dialogCard(ctx *ui.Context) ui.Element {
	return ui.Column(ctx).FillWidth().Background(dialogCardBg).Border(1, dialogLine).Radius(6).Padding(12).Gap(8)
}

func dialogSectionTitle(ctx *ui.Context, title, hint string) {
	ui.Row(ctx).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(ctx, title).Bold().FontSize(13).TextColor(consoleText)
		if hint != "" {
			ui.Spacer(ctx)
			ui.Text(ctx, hint).FontSize(12).TextColor(consoleMuted).SingleLine().Tooltip(hint)
		}
	})
}

func dialogBadge(ctx *ui.Context, text, tone string) ui.Element {
	fg, bg, _ := dialogTone(tone)
	return ui.Row(ctx).Shrink(0).Height(22).PaddingX(7).AlignItems(ui.Center).Background(bg).Radius(3).Children(func() {
		ui.Text(ctx, text).FontSize(12).TextColor(fg).Bold().SingleLine()
	})
}

func dialogStepBadge(ctx *ui.Context, number int) {
	ui.Row(ctx).Size(22, 22).Radius(11).Background(consoleAccentBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		ui.Textf(ctx, "%d", number).FontSize(12).TextColor(consoleAccent).Bold()
	})
}

func dialogTargetSummary(terminals []fleet.Terminal) string {
	if len(terminals) == 0 {
		return ""
	}
	names := make([]string, 0, min(2, len(terminals)))
	for index, terminal := range terminals {
		if index >= 2 {
			break
		}
		names = append(names, nameOf(terminal))
	}
	if len(terminals) <= 2 {
		return fmt.Sprintf("%s · 共 %d 台", joinNames(names), len(terminals))
	}
	return fmt.Sprintf("%s 等 %d 台", joinNames(names), len(terminals))
}

func dialogField(ctx *ui.Context, label, value string, labelWidth float32) {
	ui.Row(ctx).FillWidth().Gap(10).AlignItems(ui.Start).Children(func() {
		ui.Text(ctx, label).Width(labelWidth).FontSize(12).TextColor(consoleMuted).SingleLine()
		ui.Text(ctx, value).Grow(1).MinWidth(0).FontSize(13).TextColor(consoleText).MaxLines(2).Tooltip(value)
	})
}

func dialogHint(ctx *ui.Context, text string) {
	ui.Text(ctx, text).FontSize(12).TextColor(consoleMuted).MaxLines(2).Tooltip(text)
}

func joinNames(names []string) string {
	if len(names) == 0 {
		return "—"
	}
	if len(names) == 1 {
		return names[0]
	}
	return names[0] + "、" + names[1]
}

func dialogFooter(ctx *ui.Context, secondary, primary string, primaryDisabled, primaryDanger bool) (bool, bool) {
	var secondaryClicked, primaryClicked bool
	ui.Row(ctx).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Spacer(ctx)
		if secondary != "" {
			secondaryClicked = kit.Button(ctx, secondary).Height(34).PaddingX(16).Clicked()
		}
		button := kit.Primary(ctx, primary).Height(34).PaddingX(18).Disabled(primaryDisabled)
		if primaryDanger {
			button.Background(ctx.Theme().Danger)
		}
		primaryClicked = button.Clicked()
	})
	return secondaryClicked, primaryClicked
}

func actionDialogStyle(kind string) (icon, tone string, danger bool) {
	switch kind {
	case "shutdown":
		return "shutdown", "danger", true
	case "reboot":
		return "reboot", "danger", true
	case "remove":
		return "remove", "danger", true
	case "revoke":
		return "close", "danger", true
	case "acknowledge":
		return "details", "danger", true
	case "cancel_shutdown":
		return "cancel_shutdown", "warn", false
	case "cancel":
		return "close", "warn", false
	case "wake":
		return "wake", "info", false
	case "boot_system":
		return "boot_system", "info", false
	case "enter_cloudos":
		return "enter_cloudos", "info", false
	case "notify":
		return "notify", "info", false
	case "assist":
		return "assist", "info", false
	case "pair":
		return "group", "info", false
	case "rename":
		return "rename", "neutral", false
	case "group":
		return "group", "neutral", false
	default:
		return "details", "info", false
	}
}

func taskTone(status string) string {
	switch status {
	case "verified", "success", "opened", "ended":
		return "success"
	case "failed", "blocked", "expired", "rejected":
		return "danger"
	case "uncertain", "unverified", "cancelled":
		return "warn"
	default:
		return "info"
	}
}

func preflightTone(stage string) string {
	switch stage {
	case "直接执行":
		return "success"
	case "需重启":
		return "info"
	case "已阻止", "不支持", "冲突":
		return "danger"
	case "跳过":
		return "neutral"
	default:
		return "warn"
	}
}

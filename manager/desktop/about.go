package main

import (
	"runtime"

	kit "clouddesktop/desktop-ui"
	"github.com/egoist/mygo/ui"
)

// version 可通过 -ldflags "-X main.version=..." 覆盖（packaging/build.py 会自动注入）。
var version = "1.0.0"

const (
	developerJiuName  = "JiuXIa2025"
	developerJiuURL   = "https://github.com/JiuXIa2025"
	developerTeamName = "MatrixClassTeam"
	developerTeamURL  = "https://github.com/MatrixClass"
)

func developerLink(ctx *ui.Context, key, label, target string, onErr func(error)) {
	button := ui.ButtonBase(ctx.Key(key)).Height(28).PaddingX(4).Radius(4).Cursor(ui.CursorPointer)
	if button.Hovered() {
		button.Background(ui.Hex("#F2F7FF"))
	}
	button.Children(func() {
		ui.Text(ctx, label).FontSize(14).TextColor(ctx.Theme().Accent)
	})
	if button.Clicked() {
		ctx.OpenURLThen(target, onErr)
	}
}

func (app *desktop) aboutDialog(ctx *ui.Context) {
	ui.Modal(ctx.Key("about"), &app.showAbout, func() {
		width, _ := ctx.Size()
		dialogWidth := min(480, width-96)
		ui.Column(ctx).Width(dialogWidth).Gap(12).Children(func() {
			dialogHeader(ctx, "about", "关于管理端", "OpenTCI 云桌面管理控制台", "info")

			dialogCard(ctx).Children(func() {
				dialogSectionTitle(ctx, "OpenTCI 管理端", "终端、映像与集群任务管理")
				ui.Row(ctx).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(ctx, "版本号").Width(72).FontSize(12).TextColor(consoleMuted).SingleLine()
					ui.Textf(ctx, "v%s", version).FontSize(14).Bold().TextColor(consoleText)
					// 检查更新功能暂未实现，仅展示按钮。
					kit.Button(ctx.Key("check-update"), "检查更新").Height(28).PaddingX(10)
				})
				dialogField(ctx, "运行平台", runtime.GOOS+" / "+runtime.GOARCH+" · "+runtime.Version(), 72)
			})

			dialogCard(ctx).Children(func() {
				dialogSectionTitle(ctx, "开发者", "")
				kit.Muted(ctx, "点击开发者名称可打开对应的 GitHub 主页。").FontSize(12)
				ui.Row(ctx).AlignItems(ui.Center).Gap(4).Children(func() {
					developerLink(ctx, "dev-jiu", developerJiuName, developerJiuURL, func(err error) {
						app.aboutError = ""
						if err != nil {
							app.aboutError = err.Error()
						}
					})
					ui.Text(ctx, " and ").FontSize(14).TextColor(consoleMuted)
					developerLink(ctx, "dev-team", developerTeamName, developerTeamURL, func(err error) {
						app.aboutError = ""
						if err != nil {
							app.aboutError = err.Error()
						}
					})
				})
				if app.aboutError != "" {
					dialogNotice(ctx, "danger", app.aboutError)
				}
			})

			_, closed := dialogFooter(ctx, "", "关闭", false, false)
			if closed {
				app.showAbout = false
			}
		})
	})
}

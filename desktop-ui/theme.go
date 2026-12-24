package desktopui

import "github.com/egoist/mygo/ui"

func Apply(ctx *ui.Context) *ui.Theme {
	theme := ui.LightTheme()
	theme.Background = ui.Hex("#F3F6FB")
	theme.Surface = ui.Hex("#FFFFFF")
	theme.SurfaceHover = ui.Hex("#EDF3FF")
	theme.SurfacePressed = ui.Hex("#DFEAFF")
	theme.Border = ui.Hex("#DCE3EF")
	theme.Text = ui.Hex("#172841")
	theme.TextMuted = ui.Hex("#586B85")
	theme.Accent = ui.Hex("#2463DC")
	theme.AccentHover = ui.Hex("#1955C2")
	theme.AccentPressed = ui.Hex("#153F9F")
	theme.Focus = theme.Accent
	theme.Success = ui.Hex("#087B60")
	theme.Warning = ui.Hex("#A36105")
	theme.Danger = ui.Hex("#BC3145")
	theme.FontSize = 14
	theme.Radius = 7
	ctx.SetTheme(theme)
	return theme
}

func Card(ctx *ui.Context) ui.Element {
	theme := ctx.Theme()
	return ui.Column(ctx).Background(theme.Surface).Border(1, theme.Border).Radius(12).Padding(16).Gap(10)
}

func Title(ctx *ui.Context, text string) ui.Element {
	return ui.Text(ctx, text).FontSize(19).Bold()
}

func Muted(ctx *ui.Context, text string) ui.Element {
	return ui.Text(ctx, text).FontSize(13).TextColor(ctx.Theme().TextMuted)
}

func Button(ctx *ui.Context, label string) ui.Element {
	return ui.Button(ctx, label).Height(34).PaddingX(13)
}

func Primary(ctx *ui.Context, label string) ui.Element {
	return ui.PrimaryButton(ctx, label).Height(34).PaddingX(13)
}

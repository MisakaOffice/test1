package desktopui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestLightThemeAndNativeControls(test *testing.T) {
	frame := ui.Render(func(ctx *ui.Context) {
		theme := Apply(ctx)
		if ctx.Theme().Dark || ctx.Theme().Accent != ui.Hex("#2463DC") || theme.Text == theme.TextMuted || theme.Surface == theme.Background {
			test.Error("expected light theme and distinct surface and text levels")
		}
		Card(ctx).FillWidth().Children(func() {
			Title(ctx, "终端管理")
			Muted(ctx, "在线")
			Button(ctx.Key("back"), "返回")
			Primary(ctx.Key("submit"), "确认")
		})
	}, 400, 260, 1)
	if frame == nil || frame.Bounds().Empty() {
		test.Fatal("empty native frame")
	}
}

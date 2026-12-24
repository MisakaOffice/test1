package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"time"

	"clouddesktop/desktop-ui"
	"clouddesktop/desktop-ui/assistance"
	"clouddesktop/guestool/internal/localipc"
	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const product = "Guestool Desktop"

func (state *desktop) bind(ctx context.Context, client services, post func(func()), notify func([]fleet.Task)) {
	var generation int
	run := func(operation func(context.Context) error, success string, saving bool) {
		if state.busy || operation == nil && state.refreshing {
			return
		}
		generation++
		current := generation
		state.busy, state.refreshing = operation != nil, true
		if state.busy {
			state.feedback = ""
		}
		go func() {
			var actionErr error
			if operation != nil {
				actionErr = operation(ctx)
			}
			readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			status, readErr := client.status(readCtx)
			available := client.available()
			post(func() {
				if ctx.Err() != nil || generation != current {
					return
				}
				state.busy, state.refreshing, state.available = false, false, available
				if actionErr != nil {
					state.feedback, state.failed = actionErr.Error(), true
				} else if operation != nil {
					state.feedback, state.failed = success, false
					if saving {
						state.dirty = false
					}
				}
				notify(state.receive(status, readErr))
			})
		}()
	}
	state.refresh = func() { run(nil, "", false) }
	state.save = func(settings fleet.Settings) {
		run(func(ctx context.Context) error {
			if client.configure(ctx, settings) != nil {
				return errors.New("保存失败，请检查管理员权限和终端设置。")
			}
			return nil
		}, "设置已提交至本地服务。", true)
	}
	state.answer = func(id int64, decision string) {
		message := map[string]string{
			"accept": "已打开本机工具，尚需在工具内确认共享。",
			"reject": "已拒绝本次请求。",
			"end":    "已报告结束，请确认已在协助工具中停止共享。",
		}
		run(func(ctx context.Context) error { return client.decide(ctx, id, decision) }, message[decision], false)
	}
}

func trayIcon() []byte {
	icon := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	blue := image.NewUniform(color.NRGBA{R: 36, G: 99, B: 220, A: 255})
	for _, rect := range []image.Rectangle{image.Rect(3, 1, 29, 31), image.Rect(1, 3, 31, 29)} {
		draw.Draw(icon, rect, blue, image.Point{}, draw.Src)
	}
	for _, rect := range []image.Rectangle{image.Rect(5, 7, 27, 21), image.Rect(14, 21, 18, 24), image.Rect(10, 24, 22, 26)} {
		draw.Draw(icon, rect, image.White, image.Point{}, draw.Src)
	}
	draw.Draw(icon, image.Rect(7, 9, 25, 19), blue, image.Point{}, draw.Src)
	var data bytes.Buffer
	_ = png.Encode(&data, icon)
	return data.Bytes()
}

func ready(startInTray bool) {
	ctx, cancel := context.WithCancel(context.Background())
	state := &desktop{guidance: assistance.Guidance()}
	window := mygo.NewWindow(mygo.WindowOptions{
		Title: product, Width: 1060, Height: 740, MinWidth: 880, MinHeight: 600,
		BackgroundColor: "#F3F6FB", Content: ui.View(state.view),
	})
	icon := trayIcon()
	_ = window.SetIcon(icon)
	show := func(page string) {
		if page != "" {
			state.page = page
		}
		if window.IsMinimized() {
			window.Restore()
		}
		window.Show()
		window.Focus()
		window.Invalidate()
	}
	mygo.App.OnSecondInstance(func([]string, string) { show("") })
	mygo.App.OnNotificationClick(func(id string) {
		show(when(id == "assist", "远程协助", "通知中心"))
	})
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "打开终端助手", Click: func(*mygo.MenuItem, *mygo.Window) { show("设备概览") }},
		{Label: "通知中心", Click: func(*mygo.MenuItem, *mygo.Window) { show("通知中心") }},
		{Label: "远程协助", Click: func(*mygo.MenuItem, *mygo.Window) { show("远程协助") }},
		mygo.Separator(),
		{Label: "退出终端助手", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})
	tray, err := mygo.NewTray(mygo.TrayOptions{ID: "guestool", Icon: icon, ToolTip: product, Menu: menu})
	state.tray = err == nil
	if state.tray {
		if startInTray {
			window.Hide()
		}
		tray.OnClick(func() { show("") })
		quitting := false
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { quitting = true })
		window.OnClose(func(event *mygo.CloseEvent) {
			if !quitting {
				event.PreventDefault()
				window.Hide()
			}
		})
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { tray.Destroy() })
	}
	window.OnClosed(cancel)
	client := services{status: localipc.Status, configure: localipc.Configure, respond: localipc.Respond, available: assistance.Available, launch: assistance.Launch}
	state.bind(ctx, client, window.Update, func(alerts []fleet.Task) {
		if len(alerts) == 0 {
			return
		}
		kind := "notify"
		for _, task := range alerts {
			if task.Type == "assist" {
				kind = "assist"
				break
			}
		}
		body := when(kind == "assist", "收到协助请求，请核实来源后决定是否接受。", "收到新的管理通知，点击查看详情。")
		note := mygo.NewNotification(mygo.NotificationOptions{ID: kind, Title: product, Body: body})
		go func() { _ = note.ShowContext(ctx) }()
	})
	state.refresh()
	go func() {
		timer := time.NewTicker(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				window.Update(state.refresh)
			}
		}
	}()
}

func main() {
	desktopui.PrepareRenderer()
	tray := flag.Bool("tray", false, "登录时最小化到系统托盘")
	flag.Parse()
	mygo.App.SetName(product)
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	mygo.App.WhenReady(func() { ready(*tray) })
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

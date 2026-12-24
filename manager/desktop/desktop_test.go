package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type recorder struct {
	commands chan fleet.Command
	edits    []fleet.Edit
}

func (fake *recorder) Snapshot(context.Context) (fleet.Snapshot, error) {
	return fleet.Snapshot{Terminals: sample()}, nil
}

func (fake *recorder) Dispatch(_ context.Context, command fleet.Command) error {
	fake.commands <- command
	return nil
}

func (fake *recorder) Edit(_ context.Context, edit fleet.Edit) error {
	if edit.ID == 2 {
		return errors.New("没有权限")
	}
	fake.edits = append(fake.edits, edit)
	return nil
}

func TestPartialEditReportsFailure(test *testing.T) {
	client := &recorder{}
	form := draft{kind: "group", value: "前台", terminals: sample()}
	if err := form.submit(test.Context(), client); err == nil || len(client.edits) != 1 {
		test.Fatal(client.edits, err)
	}
}

func TestNativeNavigationAndConfirmation(test *testing.T) {
	for _, width := range []int{820, 1320} {
		app := newDesktop(test.Context(), "config")
		client := &recorder{commands: make(chan fleet.Command, 2)}
		app.client = client
		app.data, _ = client.Snapshot(test.Context())
		app.synced = time.Now()
		view := ui.NewTester(app.view, width, 660)
		click := func(label string) {
			test.Helper()
			if err := view.Click(label); err != nil {
				test.Fatalf("%d %s: %v; %v", width, label, err, view.Texts())
			}
		}
		for _, page := range []string{"任务中心", "操作审计", "连接设置", "终端管理"} {
			click(page)
		}
		click("详情")
		if !view.HasText("最近心跳") {
			test.Fatalf("no detail at %d", width)
		}
		click("关闭")
		click("全选筛选结果")
		if len(targets(sample(), app.selected)) != 3 {
			test.Fatal(app.selected)
		}
		click("全选筛选结果")
		click("选择 设计机")
		if !app.selected[9] {
			test.Fatalf("first selection: %v %v", app.selected, view.Texts())
		}
		click("选择 备用机")
		if !app.selected[9] || !app.selected[2] {
			test.Fatalf("second selection: %v %v", app.selected, view.Texts())
		}
		click("重启")
		click("返回")
		click("请求协助")
		if !view.HasText("在场并同意") {
			test.Fatal("missing consent")
		}
		click("返回")
		if len(client.commands) != 0 || app.busy {
			test.Fatal("sent without confirmation")
		}
		click("重启")
		click("确认重启")
		select {
		case cmd := <-client.commands:
			if cmd.Type != "reboot" || len(cmd.IDs) != 1 || cmd.IDs[0] != 9 || cmd.Payload.DelaySeconds != 60 {
				test.Fatal(cmd)
			}
		case <-time.After(time.Second):
			test.Fatal("not dispatched")
		}
	}
}

func TestRejectedConnectionKeepsCurrentSession(test *testing.T) {
	app := newDesktop(test.Context(), "config")
	app.client = &recorder{}
	app.endpoint = "http://localhost"
	app.page = "连接设置"
	app.synced = time.Now()
	app.address, app.token = "https://another.example", "secret"
	app.open = func(_ context.Context, address, token string) (service, string, error) {
		return nil, "", errors.New("认证失败")
	}
	view := ui.NewTester(app.view, 820, 600)
	if err := view.Click("高级设置"); err != nil {
		test.Fatal(err)
	}
	if err := view.Click("验证并连接"); err != nil {
		test.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for app.busy && time.Now().Before(deadline) {
		view.Frame()
	}
	if app.token != "" || app.endpoint != "http://localhost" || !view.HasText("认证失败") {
		test.Fatal(view.Texts())
	}
}

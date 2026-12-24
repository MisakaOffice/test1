package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type onboardingRecorder struct {
	recorder
	data      fleet.Snapshot
	approved  [][]string
	failure   error
	syncIssue error
}

func (client *onboardingRecorder) Snapshot(context.Context) (fleet.Snapshot, error) {
	return client.data, client.syncIssue
}

func (client *onboardingRecorder) Approve(_ context.Context, ids []string) error {
	client.approved = append(client.approved, ids)
	return client.failure
}

func pendingSample() []fleet.PendingDevice {
	return []fleet.PendingDevice{
		{ID: "request-a", Name: "实验机甲", IP: "192.0.2.11", MAC: "02:00:00:00:00:11", OS: "windows", InstanceID: "win-11"},
		{ID: "request-b", Name: "实验机乙", IP: "192.0.2.12", MAC: "02:00:00:00:00:12", OS: "cloudos", InstanceID: "cloudos"},
	}
}

func settleDesktop(test *testing.T, app *desktop, view *ui.Tester) {
	test.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for app.busy && time.Now().Before(deadline) {
		view.Frame()
	}
	if app.busy {
		test.Fatal("desktop request did not finish")
	}
}

func TestPendingExplicitBatchReview(test *testing.T) {
	for _, width := range []int{820, 1280} {
		client := &onboardingRecorder{data: fleet.Snapshot{Pending: pendingSample()}}
		app := newDesktop(test.Context(), "test")
		app.client = client
		app.accept(client.data)
		view := ui.NewTester(app.view, width, 600)
		click := func(label string) {
			test.Helper()
			if err := view.Click(label); err != nil {
				test.Fatal(label, err, view.Texts())
			}
			settleDesktop(test, app, view)
		}
		for _, text := range []string{"待接入", "实验机甲", "192.0.2.11", "Windows", "02:00:00:00:00:12", "win-11"} {
			if !view.HasText(text) {
				test.Fatal(text, view.Texts())
			}
		}
		if view.HasText("令牌") || len(app.pendingIDs()) != 0 {
			test.Fatal(view.Texts())
		}
		_ = view.Click("一键接入")
		if app.busy || len(client.approved) != 0 {
			test.Fatal("empty selection approved")
		}
		click("全选待接入设备")
		if len(app.pendingIDs()) != 2 {
			test.Fatal(app.pendingIDs())
		}
		click("选择待接入 实验机甲")
		click("一键接入")
		if !reflect.DeepEqual(client.approved, [][]string{{"request-b"}}) || len(app.pendingIDs()) != 0 {
			test.Fatal(client.approved, app.pendingIDs())
		}
		click("全选待接入设备")
		click("一键接入")
		if !reflect.DeepEqual(client.approved[1], []string{"request-a", "request-b"}) {
			test.Fatal(client.approved)
		}
	}
}

func TestPendingSnapshotDoesNotExpandSelection(test *testing.T) {
	client := &onboardingRecorder{data: fleet.Snapshot{Pending: pendingSample(), Terminals: sample()}}
	app := newDesktop(test.Context(), "test")
	app.client = client
	app.accept(client.data)
	app.selected[9] = true
	view := ui.NewTester(app.view, 820, 600)
	for _, label := range []string{"待接入", "全选待接入设备"} {
		if err := view.Click(label); err != nil {
			test.Fatal(err, view.Texts())
		}
	}
	updated := pendingSample()
	updated[0].MAC = "02:00:00:00:00:ff"
	updated = append(updated, fleet.PendingDevice{ID: "new", Name: "新发现"})
	app.accept(fleet.Snapshot{Pending: updated, Terminals: sample()})
	if !reflect.DeepEqual(app.pendingIDs(), []string{"request-b"}) || !app.selected[9] {
		test.Fatal(app.pendingIDs(), app.selected)
	}
	app.syncError = "同步失败"
	view.Frame()
	_ = view.Click("一键接入")
	if app.busy || len(client.approved) != 0 {
		test.Fatal("submitted stale snapshot")
	}
	app.accept(fleet.Snapshot{DiscoveryError: "发现通道不可用", Terminals: sample()})
	view.Frame()
	if !view.HasText("发现通道不可用") || len(app.pendingIDs()) != 0 {
		test.Fatal(view.Texts())
	}
}

func TestSettingsHideManualCredentials(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	app.client, app.synced, app.endpoint = &recorder{}, time.Now(), "https://192.0.2.44"
	view := ui.NewTester(app.view, 820, 600)
	if view.HasText("令牌") || !view.HasText("自动发现") {
		test.Fatal(view.Texts())
	}
	if err := view.Click("连接设置"); err != nil {
		test.Fatal(err)
	}
	if view.HasText(app.endpoint) || view.HasText("访问令牌") || view.HasText("服务地址") {
		test.Fatal(view.Texts())
	}
	if err := view.Click("高级设置"); err != nil || !view.HasText("访问令牌") || !view.HasText(app.endpoint) {
		test.Fatal(err, view.Texts())
	}
	if !view.HasText("本机管理接口与局域网接入分离。普通终端无需手动配置；跨网段远程管理才需要单独配置 HTTPS。") || view.HasText("内嵌服务默认只监听本机") {
		test.Fatal(view.Texts())
	}
}

func TestApprovalDisconnectDoesNotReplay(test *testing.T) {
	client := &onboardingRecorder{data: fleet.Snapshot{Pending: pendingSample()}, syncIssue: errors.New("dial 192.0.2.99")}
	app := newDesktop(test.Context(), "test")
	app.client = client
	app.accept(client.data)
	view := ui.NewTester(app.view, 820, 600)
	for _, label := range []string{"全选待接入设备", "一键接入"} {
		if err := view.Click(label); err != nil {
			test.Fatal(err, view.Texts())
		}
	}
	settleDesktop(test, app, view)
	if len(client.approved) != 1 || app.syncError == "" || view.HasText("192.0.2.99") || len(app.pendingIDs()) != 0 {
		test.Fatal(client.approved, view.Texts())
	}
	client.syncIssue = nil
	client.data = fleet.Snapshot{Terminals: sample()}
	app.next = time.Now().Add(-time.Second)
	view.Frame()
	settleDesktop(test, app, view)
	if app.syncError != "" || app.connectionError != "" || len(client.approved) != 1 || !view.HasText("设计机") {
		test.Fatal(app.syncError, app.connectionError, client.approved, view.Texts())
	}
}

func TestApprovalLimitAndRejection(test *testing.T) {
	client := &onboardingRecorder{failure: errors.New("没有权限")}
	for index := 0; index < 1025; index++ {
		client.data.Pending = append(client.data.Pending, fleet.PendingDevice{ID: fmt.Sprint(index), Name: fmt.Sprintf("PC-%d", index)})
	}
	app := newDesktop(test.Context(), "test")
	app.client = client
	app.accept(client.data)
	view := ui.NewTester(app.view, 820, 600)
	if err := view.Click("全选待接入设备"); err != nil || !view.HasText("1024") {
		test.Fatal(err, view.Texts())
	}
	_ = view.Click("一键接入")
	if app.busy || len(client.approved) != 0 {
		test.Fatal("oversized request submitted")
	}
	client.data.Pending = client.data.Pending[:2]
	app.accept(client.data)
	view.Frame()
	if err := view.Click("一键接入"); err != nil {
		test.Fatal(err)
	}
	settleDesktop(test, app, view)
	if !view.HasText("没有权限") || app.notice != "" || len(app.pendingIDs()) != 0 || len(client.approved) != 1 {
		test.Fatal(view.Texts())
	}
}

func TestLocalStartupAndMissingRemoteToken(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	client := &onboardingRecorder{data: fleet.Snapshot{Pending: pendingSample()}}
	app.open = func(_ context.Context, address, token string) (service, string, error) {
		if address != "" || token != "" {
			return nil, "", errors.New("unexpected remote options")
		}
		return client, "local", nil
	}
	app.startup("", "ignored")
	view := ui.NewTester(app.view, 820, 600)
	settleDesktop(test, app, view)
	if !app.local || !view.HasText("实验机甲") || len(client.approved) != 0 {
		test.Fatal(view.Texts())
	}
	remote := newDesktop(test.Context(), "test")
	remote.startup("https://remote.example", "")
	if remote.retry != nil || !remote.advanced || remote.page != "连接设置" {
		test.Fatal("missing remote credentials fell back to local")
	}
}

func TestStartupRetryAndManualOverride(test *testing.T) {
	for _, manual := range []bool{false, true} {
		app := newDesktop(test.Context(), "test")
		var calls []string
		app.open = func(_ context.Context, address, token string) (service, string, error) {
			calls = append(calls, address+"|"+token)
			if len(calls) == 1 {
				return nil, "", errors.New("dial 192.0.2.44:9843")
			}
			return &recorder{}, address, nil
		}
		app.startup("https://192.0.2.44", "startup-secret")
		view := ui.NewTester(app.view, 820, 600)
		settleDesktop(test, app, view)
		if app.page != "终端管理" || !view.HasText("重试") || view.HasText("192.0.2.44") || app.token != "" || len(calls) != 1 {
			test.Fatal(app.page, view.Texts(), len(calls))
		}
		want := "https://192.0.2.44|startup-secret"
		if manual {
			for _, label := range []string{"连接设置", "高级设置"} {
				if err := view.Click(label); err != nil {
					test.Fatal(err, view.Texts())
				}
			}
			app.next = time.Now().Add(-time.Second)
			app.address, app.token = "https://manual.example", "manual-secret"
			view.Frame()
			if app.busy || len(calls) != 1 || app.token != "manual-secret" {
				test.Fatal("retry interrupted manual setup")
			}
			if err := view.Click("验证并连接"); err != nil {
				test.Fatal(err, view.Texts())
			}
			want = "https://manual.example|manual-secret"
		} else {
			app.next = time.Now().Add(-time.Second)
			view.Frame()
		}
		settleDesktop(test, app, view)
		if len(calls) != 2 || calls[1] != want || app.client == nil || !strings.HasPrefix(want, app.endpoint+"|") {
			test.Fatal("wrong retry target", len(calls), app.endpoint)
		}
		app.next = time.Now().Add(-time.Second)
		view.Frame()
		settleDesktop(test, app, view)
		if len(calls) != 2 || app.syncError != "" {
			test.Fatal("stale connection retried", len(calls), app.syncError)
		}
	}
}

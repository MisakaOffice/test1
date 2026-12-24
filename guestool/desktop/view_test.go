package main

import (
	"errors"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

func TestOverviewShowsRecentTasks(test *testing.T) {
	state := sampleDesktop()
	window := ui.NewTester(state.view, 1060, 740)
	if !window.HasText("最近任务") || !window.HasText("等待你的确认") {
		test.Fatal(window.Texts())
	}
	if err := window.Click("全部任务"); err != nil || state.page != "任务记录" {
		test.Fatal("task shortcut", err)
	}
}

func TestNoStaleConsent(test *testing.T) {
	state := sampleDesktop()
	state.page = "远程协助"
	state.receive(fleet.LocalStatus{}, errors.New("offline"))
	window := ui.NewTester(state.view, 880, 600)
	for _, label := range []string{"接受并打开工具", "拒绝"} {
		if action, ok := window.Access(label); !ok || !action.Disabled {
			test.Fatal("enabled stale action", label)
		}
	}
}

func sampleDesktop() *desktop {
	state := &desktop{available: true, guidance: "请核实协助人员身份。"}
	state.receive(fleet.LocalStatus{
		ServerURL: "https://fleet.example.org",
		Terminal: fleet.Terminal{ID: 8, Name: "研发终端", Online: true,
			Inventory: fleet.Inventory{Hostname: "guest-08", CPU: "Example CPU", MemoryBytes: 16 << 30},
			Metrics:   fleet.Metrics{CPUPercent: 23.5, UptimeSeconds: 90000}},
		Tasks: []fleet.Task{
			{ID: 7, Type: "assist", Status: "running", Payload: fleet.Payload{Message: "维修申请"}},
			{ID: 2, Type: "notify", Status: "success", Payload: fleet.Payload{Message: "周五维护"}},
		}, Logs: []string{"service ready"},
	}, nil)
	return state
}

func TestNativeNavigation(test *testing.T) {
	state := sampleDesktop()
	window := ui.NewTester(state.view, 880, 600)
	for _, screen := range []struct{ page, text string }{
		{"设备概览", "研发终端"}, {"连接信息", "管理连接"},
		{"性能监控", "23.5%"}, {"硬件清单", "Example CPU"},
		{"任务记录", "维修申请"}, {"通知中心", "周五维护"},
		{"远程协助", "请核实协助人员身份。"}, {"终端设置", "保存设置"},
		{"服务诊断", "本地服务"}, {"运行日志", "service ready"}, {"关于", "Guestool Desktop"},
	} {
		if err := window.Click(screen.page); err != nil {
			test.Fatal(err)
		}
		if !window.HasText(screen.text) {
			test.Fatalf("%s: %q", screen.page, window.Texts())
		}
		if window.HasText(state.snapshot.ServerURL) || window.HasText("注册令牌：") {
			test.Fatalf("%s exposed advanced settings", screen.page)
		}
	}
}

func TestApprovalAndAdvancedSettings(test *testing.T) {
	state := sampleDesktop()
	state.receive(fleet.LocalStatus{Terminal: fleet.Terminal{Name: "前台", LANStatus: "等待管理端批准"}}, nil)
	window := ui.NewTester(state.view, 880, 600)
	if !window.HasText("等待管理端批准") {
		test.Fatal(window.Texts())
	}
	for _, label := range []string{"终端设置", "高级设置", "注册令牌"} {
		if err := window.Click(label); err != nil {
			test.Fatal(err)
		}
	}
	window.Type("discard-me")
	if err := window.Click("收起高级设置"); err != nil || state.draft.EnrollmentToken != "" || window.HasText("服务器地址：") {
		test.Fatal("hidden credential retained", err)
	}
}

func TestAssistanceActions(test *testing.T) {
	for _, example := range []struct{ status, label, decision string }{
		{"running", "接受并打开工具", "accept"}, {"running", "拒绝", "reject"}, {"opened", "结束协助", "end"},
	} {
		state := sampleDesktop()
		state.snapshot.Tasks[0].Status = example.status
		calls := 0
		state.answer = func(id int64, decision string) {
			calls++
			if id != 7 || decision != example.decision {
				test.Fatalf("unexpected %d %s", id, decision)
			}
		}
		window := ui.NewTester(state.view, 880, 600)
		if err := window.Click("远程协助"); err != nil {
			test.Fatal(err)
		}
		if calls != 0 {
			test.Fatal("responded without consent")
		}
		if err := window.Click(example.label); err != nil {
			test.Fatal(err)
		}
		if calls != 1 {
			test.Fatalf("got %d responses", calls)
		}
	}
}

func TestSettingsSubmission(test *testing.T) {
	state := sampleDesktop()
	var sent fleet.Settings
	state.save = func(settings fleet.Settings) { sent = settings }
	window := ui.NewTester(state.view, 880, 600)
	if err := window.Click("终端设置"); err != nil {
		test.Fatal(err)
	}
	if err := window.Click("高级设置"); err != nil {
		test.Fatal(err)
	}
	if err := window.Click("注册令牌"); err != nil {
		test.Fatal(err)
	}
	window.Type("token-secret")
	if strings.Contains(strings.Join(window.Texts(), " "), "token-secret") {
		test.Fatal("unmasked token")
	}
	if err := window.Click("保存设置"); err != nil {
		test.Fatal(err)
	}
	if sent.EnrollmentToken != "token-secret" || sent.Name != "研发终端" || state.draft.EnrollmentToken != "" {
		test.Fatal("settings not submitted or token retained")
	}
}

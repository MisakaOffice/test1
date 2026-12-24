package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

func labDevice() fleet.Terminal {
	return fleet.Terminal{
		ID: 9, Name: "设计机", Online: true, Inventory: fleet.Inventory{OS: "windows"}, InstanceID: "win-a",
		Capabilities: []string{"enter_cloudos", "notify"},
		Systems: []fleet.System{
			{ID: "win-a", Name: "办公", OS: "windows", Alias: "office", Mode: "persist", Revision: "V2"},
			{ID: "linux-b", Name: "教学", OS: "linux", Alias: "lab", Mode: "restore", Revision: "V3"},
		},
		Bindings: []fleet.Binding{{OS: "cloudos", InstanceID: "cloudos"}, {OS: "windows", InstanceID: "win-a"}, {OS: "linux", InstanceID: "linux-b"}},
	}
}

func TestBootPreflightAndWire(test *testing.T) {
	form := draft{kind: "boot_system", alias: " lab ", mode: "restore", ids: []int64{9}}
	for _, scenario := range []struct {
		change func(*fleet.Terminal)
		want   string
	}{
		{func(device *fleet.Terminal) {}, "需重启"},
		{func(device *fleet.Terminal) { device.Capabilities = nil }, "不支持"},
		{func(device *fleet.Terminal) { device.Online = false }, "离线"},
		{func(device *fleet.Terminal) { device.Systems[0].Alias = "lab" }, "冲突"},
		{func(device *fleet.Terminal) { device.Systems[0].Alias = "LAB" }, "冲突"},
		{func(device *fleet.Terminal) { device.Systems[1].Alias = "LAB" }, "找不到"},
		{func(device *fleet.Terminal) { device.Systems[1].Alias = "other" }, "找不到"},
		{func(device *fleet.Terminal) { device.Bindings[2].OS = "windows" }, "未绑定"},
		{func(device *fleet.Terminal) { device.Bindings = device.Bindings[1:] }, "CloudOS 未绑定"},
		{func(device *fleet.Terminal) { device.InstanceID = "unknown" }, "当前实例"},
		{func(device *fleet.Terminal) {
			device.Inventory.OS, device.InstanceID = "cloudos", "cloudos"
			device.Capabilities = []string{"boot_system"}
		}, "直接执行"},
	} {
		device := labDevice()
		scenario.change(&device)
		if result := form.check(device); !strings.Contains(result.stage+result.reason, scenario.want) {
			test.Errorf("want %s, got %+v", scenario.want, result)
		}
	}
	form.terminals = []fleet.Terminal{labDevice()}
	cmd, err := form.command()
	if err != nil || cmd.Payload != (fleet.Payload{Alias: "lab", Mode: "restore"}) {
		test.Fatal(cmd, err)
	}
	for _, alias := range []string{" ", "a\nb"} {
		form.alias = alias
		if _, err := form.command(); err == nil {
			test.Fatal("invalid alias accepted")
		}
	}
	form.alias, form.mode = "lab", "auto"
	if _, err := form.command(); err == nil {
		test.Fatal("invalid mode accepted")
	}
	form.kind = "enter_cloudos"
	cmd, err = form.command()
	if err != nil || cmd.Payload != (fleet.Payload{}) {
		test.Fatal(cmd, err)
	}
	form.tasks = []fleet.Task{{TerminalID: 9, Type: "boot_system", Status: "waiting_guest"}}
	if result := form.check(labDevice()); result.stage != "冲突" {
		test.Fatal(result)
	}
}

func TestUnifiedDialogDispatch(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	client := &recorder{commands: make(chan fleet.Command, 1)}
	app.client, app.synced = client, time.Now()
	first, second := labDevice(), labDevice()
	second.ID, second.Name = 2, "备用机"
	second.Systems[1].ID, second.Bindings[2].InstanceID = "linux-c", "linux-c"
	app.data.Terminals = []fleet.Terminal{first, second}
	view := ui.NewTester(app.view, 820, 600)
	click := func(label string) {
		test.Helper()
		if err := view.Click(label); err != nil {
			test.Fatal(label, err, view.Texts())
		}
	}
	click("全选筛选结果")
	click("返回 CloudOS")
	if !view.HasText("会重启") {
		test.Fatal(view.Texts())
	}
	click("返回")
	click("启动系统")
	click("统一别名")
	view.Type("lab")
	click("还原模式")
	if !view.HasText("放弃临时内容") || !view.HasText("linux-c") || !view.HasText("linux-b") || len(client.commands) != 0 {
		test.Fatal(view.Texts())
	}
	click("确认启动系统")
	select {
	case cmd := <-client.commands:
		if cmd.Type != "boot_system" || !reflect.DeepEqual(cmd.IDs, []int64{9, 2}) || cmd.Payload != (fleet.Payload{Alias: "lab", Mode: "restore"}) {
			test.Fatal(cmd)
		}
	case <-time.After(time.Second):
		test.Fatal("no dispatch")
	}
}

func TestBlockedInventoryAndOffline(test *testing.T) {
	form := draft{kind: "boot_system", alias: "lab", mode: "restore", ids: []int64{9}}
	for _, revision := range []string{"", "  "} {
		device := labDevice()
		device.Systems[1].Revision = revision
		if result := form.check(device); result.eligible() || !strings.Contains(result.reason, "修订") {
			test.Fatal(result)
		}
	}
	for _, mode := range []string{"persist", "", "unknown"} {
		device := labDevice()
		device.Systems[1].Mode = mode
		if result := form.check(device); result.eligible() || !strings.Contains(result.reason, "模式") {
			test.Fatal(result)
		}
		if device.Systems[1].Mode != mode {
			test.Fatal("preflight changed inventory mode")
		}
	}
	device := labDevice()
	device.Online = false
	for _, kind := range []string{"boot_system", "enter_cloudos", "reboot", "notify", "assist", "shutdown", "cancel_shutdown"} {
		form.kind = kind
		if result := form.check(device); result.stage != "已阻止" || result.eligible() || !strings.Contains(result.reason, "离线") {
			test.Errorf("%s: %+v", kind, result)
		}
	}
	form.kind = "wake"
	if !form.check(device).eligible() {
		test.Fatal("offline wake must remain available")
	}
}

func TestBlockedDialogAndStageSummary(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	client := &recorder{commands: make(chan fleet.Command, 1)}
	app.client, app.synced = client, time.Now()
	app.data.Terminals = []fleet.Terminal{labDevice()}
	app.selected[9] = true
	app.prepare("boot_system", app.data.Terminals)
	app.form.alias = "lab"
	view := ui.NewTester(app.view, 1280, 680)
	if !view.HasText("模式不符") || !view.HasText("不会更改") || app.validate() == nil {
		test.Fatal(view.Texts())
	}
	app.confirm = false
	app.page = "任务中心"
	for index, status := range []string{"waiting_cloudos", "waiting_guest", "blocked", "verified", "skipped", "uncertain"} {
		app.data.Tasks = append(app.data.Tasks, fleet.Task{ID: int64(index + 1), Batch: "lab-1", Type: "boot_system", Status: status, TerminalID: 9})
	}
	view.Frame()
	for _, text := range []string{"批次 lab-1", "等待 CloudOS", "等待目标实例", "已阻止", "已验收", "已跳过", "结果待核对", "等待交接 2"} {
		if !view.HasText(text) {
			test.Fatal(text, view.Texts())
		}
	}
	if strings.Contains(taskStage(fleet.Task{Type: "boot_system", Status: "success"}), "成功") {
		test.Fatal("unverified boot shown as success")
	}
}

func TestFastCloudPowerAndRefresh(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	device := fleet.Terminal{ID: 7, Online: true, InstanceID: "cloudos", Inventory: fleet.Inventory{OS: "cloudos"}, Capabilities: []string{"reboot", "fast_power"}}
	app.prepareTargets("reboot", []fleet.Terminal{device}, true)
	cmd, err := app.form.command()
	if err != nil || cmd.Payload.DelaySeconds != 3 {
		test.Fatal(cmd, err)
	}
	device.Capabilities = []string{"reboot"}
	app.prepareTargets("reboot", []fleet.Terminal{device}, true)
	if cmd, err = app.form.command(); err != nil || cmd.Payload.DelaySeconds != 60 {
		test.Fatal(cmd, err)
	}
	app.accept(fleet.Snapshot{Tasks: []fleet.Task{{Status: "queued", CreatedAt: time.Now()}}})
	if left := time.Until(app.next); left <= 0 || left > 500*time.Millisecond {
		test.Fatal("slow feedback", left)
	}
}

func TestMixedTargetsAndPowerConflicts(test *testing.T) {
	legacy := draft{kind: "reboot", minutes: "1", ids: []int64{9, 2}, terminals: sample()[:2]}
	if command, err := legacy.command(); err != nil || !reflect.DeepEqual(command.IDs, []int64{9}) {
		test.Fatal("offline legacy device should not be dispatched", command, err)
	}
	ready, offline, unsupported := labDevice(), labDevice(), labDevice()
	offline.ID, offline.Online = 10, false
	unsupported.ID, unsupported.Capabilities = 11, nil
	form := draft{kind: "boot_system", alias: "lab", mode: "restore", ids: []int64{9, 10, 11}, terminals: []fleet.Terminal{ready, offline, unsupported}}
	cmd, err := form.command()
	if err != nil || !reflect.DeepEqual(cmd.IDs, []int64{9}) {
		test.Fatal(cmd, err)
	}
	form.tasks = []fleet.Task{{ID: 14, TerminalID: 9, Type: "shutdown", Status: "scheduled", UpdatedAt: time.Now(), Payload: fleet.Payload{DelaySeconds: 60}}}
	if result := form.check(ready); result.stage != "冲突" {
		test.Fatal(result)
	}
	form.tasks[0].UpdatedAt = time.Now().Add(-2 * time.Minute)
	if !form.check(ready).eligible() {
		test.Fatal("expired power schedule still blocks switching")
	}
	form.kind = "notify"
	if form.check(unsupported).eligible() {
		test.Fatal("new guest without capability reported as supported")
	}
	form.kind, form.minutes = "reboot", "1"
	ready.Capabilities = append(ready.Capabilities, "reboot")
	form.terminals[0] = ready
	cmd, err = form.command()
	if err != nil || !reflect.DeepEqual(cmd.IDs, []int64{9}) {
		test.Fatal(cmd, err)
	}
}

func TestPairCloudOSAndUnsupportedRecorder(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	app.client = &recorder{}
	device := labDevice()
	device.Bindings = device.Bindings[1:]
	app.prepareTargets("pair", []fleet.Terminal{device}, true)
	app.form.binding = cloudBinding
	request, err := app.form.pairRequest()
	if err != nil || request != (fleet.PairRequest{ID: 9, InstanceID: "cloudos", OS: "cloudos"}) || app.validate() == nil {
		test.Fatal(request, err)
	}
	app.form.binding = fleet.Binding{InstanceID: "other", OS: "linux"}
	if _, err = app.form.pairRequest(); err == nil {
		test.Fatal("accepted unlisted instance")
	}
}

type resolutionRecorder struct {
	recorder
	job    int64
	action string
}

func (client *resolutionRecorder) Resolve(_ context.Context, job int64, action string) error {
	client.job, client.action = job, action
	return nil
}

func TestTaskResolutionRequiresConfirmation(test *testing.T) {
	for _, scenario := range []struct{ status, action, label string }{
		{"queued", "cancel", "取消任务"}, {"uncertain", "acknowledge", "人工核对"},
	} {
		app := newDesktop(test.Context(), "test")
		client := &resolutionRecorder{}
		app.client, app.synced, app.page = client, time.Now(), "任务中心"
		app.data.Tasks = []fleet.Task{
			{ID: 11, TerminalID: 5, Type: "boot_system", Status: "running"},
			{ID: 17, TerminalID: 9, Type: "boot_system", Status: scenario.status, Batch: "batch-42"},
			{ID: 18, TerminalID: 2, Type: "boot_system", Status: "unverified"},
		}
		view := ui.NewTester(app.view, 820, 600)
		click := func(label string) {
			test.Helper()
			if err := view.Click(label); err != nil {
				test.Fatal(label, err, view.Texts())
			}
		}
		if !view.HasText("未证实") || !view.HasText("已人工核对") || view.HasText("已验收 1") {
			test.Fatal(view.Texts())
		}
		click(scenario.label)
		click("返回")
		if app.busy || client.job != 0 {
			test.Fatal("resolution sent before confirmation")
		}
		click(scenario.label)
		if scenario.action == "acknowledge" {
			if app.validate() == nil {
				test.Fatal("missing manual check accepted")
			}
			click("我已核对该终端的实际状态")
		}
		app.data.Tasks[1].Status = "running"
		if app.validate() == nil {
			test.Fatal("stale task accepted")
		}
		app.data.Tasks[1].Status = scenario.status
		click("确认" + scenario.label)
		deadline := time.Now().Add(time.Second)
		for app.busy && time.Now().Before(deadline) {
			view.Frame()
		}
		if app.busy || client.job != 17 || client.action != scenario.action {
			test.Fatal(client.job, client.action, view.Texts())
		}
	}
}

type pairRecorder struct {
	recorder
	paired, revoked fleet.PairRequest
}

func (client *pairRecorder) Pair(_ context.Context, request fleet.PairRequest) (fleet.PairCode, error) {
	client.paired = request
	return fleet.PairCode{Code: "private-once", ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (client *pairRecorder) Revoke(_ context.Context, request fleet.PairRequest) error {
	client.revoked = request
	return nil
}

func TestPairAndRevokeScope(test *testing.T) {
	client := &pairRecorder{}
	for _, kind := range []string{"pair", "revoke"} {
		app := newDesktop(test.Context(), "test")
		app.client, app.synced = client, time.Now()
		device := labDevice()
		if kind == "pair" {
			device.Bindings = device.Bindings[:2]
		}
		app.data.Terminals = []fleet.Terminal{device, {ID: 2, Name: "备用机"}}
		app.selected[2] = true
		view := ui.NewTester(app.view, 1280, 760)
		for _, label := range []string{"指令 设计机", actions[kind] + "…", "Linux · linux-b", "确认" + actions[kind]} {
			if err := view.Click(label); err != nil {
				test.Fatal(label, err, view.Texts())
			}
		}
		deadline := time.Now().Add(time.Second)
		for app.busy && time.Now().Before(deadline) {
			view.Frame()
		}
		want := fleet.PairRequest{ID: 9, InstanceID: "linux-b", OS: "linux"}
		if app.busy || !app.selected[2] {
			test.Fatal(view.Texts())
		}
		if kind == "pair" {
			if client.paired != want || !view.HasText("private-once") || strings.Contains(app.notice, "private-once") {
				test.Fatal(client.paired, view.Texts())
			}
			if err := view.Click("关闭"); err != nil || view.HasText("private-once") {
				test.Fatal(err, view.Texts())
			}
		} else if client.revoked != want {
			test.Fatal(client.revoked)
		}
	}
}

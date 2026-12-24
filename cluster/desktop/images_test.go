package main

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

func imageSample() []fleet.Terminal {
	var devices []fleet.Terminal
	for index, name := range []string{"教师机", "学生机01", "学生机02", "学生机03", "学生机04", "学生机05", "学生机06", "学生机07"} {
		device := labDevice()
		device.ID, device.Name, device.Group = int64(index+1), name, "一班"
		device.LastSeen = time.Now().Add(-time.Minute)
		device.Systems = device.Systems[:1]
		image := &device.Systems[0]
		image.ID = fmt.Sprintf("win-%02d", index)
		device.InstanceID, device.Bindings[1].InstanceID = image.ID, image.ID
		image.Alias, image.Name, image.Mode, image.LineageID = "lab", "教学环境", "restore", "classroom"
		image.Revision, image.V0SHA256, image.ContentSHA256 = "V1 r7", strings.Repeat("a", 64), strings.Repeat("b", 64)
		if index >= 4 {
			device.Group = "二班"
		}
		switch index {
		case 0:
			device.Inventory.OS, device.InstanceID = "cloudos", "cloudos"
		case 1, 2, 3:
			image.Revision, image.ContentSHA256 = "V1 r4", strings.Repeat("c", 64)
			device.Online = index != 2
			if index == 3 {
				image.BlockedReason = "工作层尚未合并"
			}
		case 4:
			device.Systems = []fleet.System{}
		case 5:
			device.Systems = nil
		case 6:
			image.Revision = "V1 r9"
		}
		devices = append(devices, device)
	}
	return devices
}

func TestBlockedImageCannotBoot(test *testing.T) {
	device := imageSample()[3]
	form := draft{kind: "boot_system", alias: "lab", mode: "restore", ids: []int64{device.ID}, terminals: []fleet.Terminal{device}}
	if result := form.check(device); result.eligible() || !strings.Contains(result.reason, "工作层尚未合并") {
		test.Fatal(result)
	}
	if _, err := form.command(); err == nil {
		test.Fatal("blocked image accepted")
	}
}

func TestImageInventoryAndSource(test *testing.T) {
	devices := imageSample()
	devices[0].Systems = append(devices[0].Systems, fleet.System{ID: "linux", Alias: "dev", OS: "linux"})
	panel := imagePanel{query: " LAB ", group: "一班"}
	rows := panel.inventory(devices)
	if len(rows) != 4 || rows[0].system.ID != "win-00" || rows[3].system.BlockedReason == "" {
		test.Fatal(rows)
	}
	if panel.choose(rows[1]) || panel.choose(rows[2]) || panel.choose(rows[3]) || !panel.choose(rows[0]) {
		test.Fatal("only online CloudOS may be a source")
	}
	for _, change := range []func(*fleet.Terminal){
		func(device *fleet.Terminal) { device.Online = false },
		func(device *fleet.Terminal) { device.Inventory.OS = "linux" },
		func(device *fleet.Terminal) { device.Systems[0].BlockedReason = "busy" },
		func(device *fleet.Terminal) { device.Systems[0].Revision = "V1 r9" },
		func(device *fleet.Terminal) { device.Systems[0].ContentSHA256 = strings.Repeat("f", 64) },
	} {
		updated := imageSample()
		change(&updated[0])
		if panel.validSource(updated) {
			test.Fatal("stale source accepted")
		}
	}
}

func TestImagePlanCoverageAndScope(test *testing.T) {
	devices := imageSample()
	panel := imagePanel{}
	panel.choose(panel.inventory(devices)[0])
	for _, device := range devices {
		panel.selected[device.ID] = true
	}
	plan := panel.plan(fleet.Snapshot{Terminals: devices})
	if len(plan.rows) != 7 || plan.groups["一班"].offline != 1 || plan.groups["二班"].selected != 4 {
		test.Fatal(plan)
	}
	for index, state := range []string{"incremental", "incremental", "conflict", "full", "unknown", "newer", "current"} {
		if plan.rows[index].diff.State != state {
			test.Fatal(index, plan.rows[index].diff)
		}
	}
	if !reflect.DeepEqual(plan.ready, []fleet.Terminal{devices[1], devices[4]}) {
		test.Fatal(plan.ready)
	}
	panel.group = "一班"
	if filtered := panel.plan(fleet.Snapshot{Terminals: devices}); len(filtered.ready) != 1 || filtered.ready[0].ID != 2 {
		test.Fatal(filtered)
	}
	if busy := panel.plan(fleet.Snapshot{Terminals: devices, Tasks: []fleet.Task{{Type: "boot_system", Status: "uncertain", TerminalID: 2}}}); len(busy.ready) != 0 {
		test.Fatal("uncertain task must be checked manually")
	}
}

func TestImagePreparationOnly(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	client := &recorder{commands: make(chan fleet.Command, 2)}
	app.client, app.synced = client, time.Now()
	app.data.Terminals = imageSample()
	app.selected[2] = true
	view := ui.NewTester(app.view, 820, 600)
	click := func(label string) {
		test.Helper()
		if err := view.Click(label); err != nil {
			test.Fatal(label, err, view.Texts())
		}
	}
	click("映像管理")
	for _, text := range []string{"别名", "实例", "修订", "模式", "环境", "工作层尚未合并"} {
		if !view.HasText(text) {
			test.Fatal(text, view.Texts())
		}
	}
	click("设为源")
	click("选择目标 学生机01")
	click("选择目标 学生机02")
	click("准备目标机")
	if !app.confirm || !view.HasText("未开始传输") || !view.HasText("写盘") || !view.HasText("会重启") || len(client.commands) != 0 {
		test.Fatal(view.Texts())
	}
	click("返回")
	click("准备目标机")
	click("确认返回 CloudOS")
	select {
	case cmd := <-client.commands:
		if cmd.Type != "enter_cloudos" || cmd.Payload != (fleet.Payload{}) || !reflect.DeepEqual(cmd.IDs, []int64{2}) {
			test.Fatal(cmd)
		}
	case <-time.After(time.Second):
		test.Fatal("no preparation request")
	}
}

func TestImageSelectionRefreshAndBlocking(test *testing.T) {
	app := newDesktop(test.Context(), "test")
	app.data.Terminals = imageSample()
	app.images.choose(app.images.inventory(app.data.Terminals)[0])
	app.images.selected[5], app.images.selected[6] = true, true
	updated := imageSample()
	updated[4].Systems = nil
	updated[5].Systems = []fleet.System{}
	app.accept(fleet.Snapshot{Terminals: updated})
	if len(app.images.selected) != 0 {
		test.Fatal("selection survived a change between missing and empty inventory")
	}
	app.images.selected[2] = true
	app.accept(fleet.Snapshot{Terminals: imageSample(), Tasks: []fleet.Task{{Type: "lan_receiver", TerminalID: 2, Status: "uncertain"}}})
	if len(app.images.plan(app.data).ready) > 0 {
		test.Fatal("unconfirmed role must not trigger reboot")
	}
	updated[0].Online = false
	app.accept(fleet.Snapshot{Terminals: updated})
	if app.images.source.device.ID != 0 || len(app.images.selected) != 0 || app.problem == "" {
		test.Fatal("stale source retained")
	}
}

func TestImagePreview(test *testing.T) {
	path := os.Getenv("CLUSTER_IMAGES_PNG")
	if path == "" {
		test.Skip("optional local image management preview")
	}
	app := newDesktop(test.Context(), "test")
	app.client, app.synced, app.page = &recorder{}, time.Now(), "映像管理"
	app.data.Terminals = imageSample()
	if os.Getenv("CLUSTER_IMAGES_PLAN") == "1" {
		app.images.choose(app.images.inventory(app.data.Terminals)[0])
		for _, device := range app.data.Terminals[1:] {
			app.images.selected[device.ID] = true
		}
	}
	savePreview(test, path, ui.NewTester(app.view, 1280, 820))
}

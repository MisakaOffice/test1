package main

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

func TestAddressFilterAndSort(t *testing.T) {
	devices := sample()
	devices[1].Inventory.IP = "10.1.2.12"
	devices[2].Inventory.IP = "10.1.2.2"
	criteria := filter{byIP: true, first: "10.1.2.3", last: "10.1.2.12", sortBy: "设备IP"}
	rows := criteria.match(devices)
	if len(rows) != 2 || rows[0].ID != 9 || rows[1].ID != 2 {
		t.Fatal(rows)
	}
	criteria.descending = true
	if criteria.match(devices)[0].ID != 2 || devices[0].ID != 9 {
		t.Fatal("incorrect order or snapshot mutated")
	}
	criteria.last = "10.1.2.1"
	if criteria.rangeError() == "" || len(criteria.match(devices)) > 0 {
		t.Fatal("invalid range showed targets")
	}
}

func TestCSVIsSafeAndMatchesRows(t *testing.T) {
	devices := sample()[:1]
	devices[0].Name = "=1+2"
	var buf bytes.Buffer
	if err := writeDevices(&buf, devices); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(buf.String(), "\ufeff"))).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][0] != "'=1+2" || !strings.Contains(buf.String(), "10.1.2.3") {
		t.Fatal(rows, err)
	}
}

func TestExportPreservesPreviousFileOnError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "设备.csv")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	err := saveExport(path, func(output io.Writer) error {
		if _, err := io.WriteString(output, "partial"); err != nil {
			return err
		}
		return io.ErrShortWrite
	})
	if err == nil {
		t.Fatal("missing export error")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
		t.Fatal(string(data), err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	if err := saveExport(path, func(output io.Writer) error { return writeDevices(output, sample()) }); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), "设计机") {
		t.Fatal(string(data), err)
	}
}

func TestDeviceHomeAndRowScope(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	client := &recorder{commands: make(chan fleet.Command, 1)}
	app.client = client
	app.synced = time.Now()
	app.data.Terminals = sample()
	app.selected[2] = true
	view := ui.NewTester(app.view, 1280, 760)
	for _, label := range []string{"设备名称", "设备IP", "公网连接", "当前系统", "设备类型", "IP类型", "云桌面版本", "GuestTool版本", "设备分组", "导出列表"} {
		if !view.HasText(label) {
			t.Fatal(label, view.Texts())
		}
	}
	if err := view.Click("指令 设计机"); err != nil {
		t.Fatal(err)
	}
	if err := view.Click("关机…"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if !app.confirm || len(app.form.ids) != 1 || app.form.ids[0] != 9 || !app.selected[2] {
		t.Fatal(app.form, app.selected)
	}
	if err := view.Click("确认关机"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for app.busy && time.Now().Before(deadline) {
		view.Frame()
	}
	if app.busy || !app.selected[2] || len(client.commands) != 1 {
		t.Fatal(app.busy, app.selected, len(client.commands))
	}
	if command := <-client.commands; command.Type != "shutdown" || len(command.IDs) != 1 || command.IDs[0] != 9 {
		t.Fatal(command)
	}
	if err := view.Click("移除 设计机"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if !app.confirm || app.form.kind != "remove" || len(app.form.ids) != 1 || app.form.ids[0] != 9 {
		t.Fatal(app.confirm, app.form)
	}
}

func TestInventoryFieldPresentation(t *testing.T) {
	cloud := fleet.Terminal{Online: true, Inventory: fleet.Inventory{
		OS: "cloudos", AgentVersion: "cloudos-fleet/1", CloudOSVersion: "1.0.14",
		DeviceType: "TCI", IPMode: "dhcp", PublicConnection: "已连接",
	}}
	checks := map[string]string{
		"公网连接": "已连接", "设备类型": "TCI", "IP类型": "自动", "云桌面版本": "1.0.14", "GuestTool版本": "",
	}
	for label, want := range checks {
		if got := cellValue(cloud, label); got != want {
			t.Fatalf("%s: got %q want %q", label, got, want)
		}
	}
	guest := fleet.Terminal{Online: true, Inventory: fleet.Inventory{
		OS: "windows", AgentVersion: "1.0.12", Board: "VMware Virtual Platform", IPMode: "static",
	}}
	checks = map[string]string{
		"公网连接": "局域网", "设备类型": "虚拟机", "IP类型": "手动", "云桌面版本": "", "GuestTool版本": "1.0.12",
	}
	for label, want := range checks {
		if got := cellValue(guest, label); got != want {
			t.Fatalf("%s: got %q want %q", label, got, want)
		}
	}
	offline := fleet.Terminal{Inventory: fleet.Inventory{OS: "windows", AgentVersion: "1.0.12", Board: "ASUS"}}
	if got := cellValue(offline, "公网连接"); got != "" {
		t.Fatalf("offline public connection = %q", got)
	}
	if got := cellValue(offline, "设备类型"); got != "物理机" {
		t.Fatalf("physical device type = %q", got)
	}
	if got := cellValue(cloud, "当前系统"); got != "云桌面系统" {
		t.Fatalf("cloud current system = %q", got)
	}
}

func TestToolbarMoreMenuAndRowActions(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	app.client = &recorder{}
	app.synced = time.Now()
	app.data.Terminals = sample()
	app.selected[9] = true
	view := ui.NewTester(app.view, 1280, 760)
	if !view.HasText("通用功能") || !view.HasText("① 主动发现") {
		t.Fatal("missing toolbar captions", view.Texts())
	}
	primary := []string{"主动发现", "一键部署", "设备信息", "调整分组", "移除终端", "开机唤醒", "关机", "重启", "返回 CloudOS", "启动系统", "发送通知", "请求协助", "映像管理", "更多操作"}
	for _, label := range primary {
		box, ok := view.Find(label)
		if !ok || box.X < 0 || box.X+box.W > 1280-8 || box.H > 50 {
			t.Fatalf("%s: %+v %v", label, box, ok)
		}
	}
	if err := view.Click("更多操作"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if !view.HasText("导出诊断日志") || !view.HasText("取消关机计划…") {
		t.Fatal("missing more actions", view.Texts())
	}
	if view.HasText("配对实例…") || view.HasText("重命名…") || view.HasText("设备信息…") {
		t.Fatal("duplicate row actions still shown in more menu", view.Texts())
	}
	if err := view.Click("取消关机计划…"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if !app.confirm || app.form.kind != "cancel_shutdown" {
		t.Fatal(app.confirm, app.form.kind)
	}
	if err := view.Click("返回"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if err := view.Click("设备信息"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if !app.detail || app.focus != 9 {
		t.Fatal(app.detail, app.focus)
	}
}

func TestToolbarCompactLayout(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	app.client = &recorder{}
	app.synced = time.Now()
	app.data.Terminals = sample()
	app.selected[9] = true
	view := ui.NewTester(app.view, 820, 620)
	if !view.HasText("设备部署") || !view.HasText("通用功能") {
		t.Fatal("missing compact captions", view.Texts())
	}
	for _, label := range []string{"主动发现", "一键部署", "设备信息", "调整分组", "移除终端", "开机唤醒", "关机", "重启", "返回 CloudOS", "启动系统", "发送通知", "请求协助", "映像管理", "更多操作"} {
		box, ok := view.Find(label)
		if !ok || box.X < 0 || box.X+box.W > 820-8 || box.H > 50 {
			t.Fatalf("%s: %+v %v", label, box, ok)
		}
	}
	if err := view.Click("映像管理"); err != nil || app.page != "映像管理" {
		t.Fatal(err, app.page)
	}
}

func TestToolbarPromptsWhenNoSelection(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	app.client = &recorder{}
	app.synced = time.Now()
	app.data.Terminals = sample()
	view := ui.NewTester(app.view, 1280, 760)
	if err := view.Click("关机"); err != nil {
		t.Fatal(err, view.Texts())
	}
	if app.confirm || app.hint == "" || !view.HasText(app.hint) {
		t.Fatal(app.confirm, app.hint, view.Texts())
	}
	if !view.HasText("关闭提示") {
		t.Fatal("missing hint dismiss", view.Texts())
	}
	if err := view.Click("关闭提示"); err != nil || app.hint != "" {
		t.Fatal(err, app.hint)
	}
	app.selected[9] = true
	view.Frame()
	if err := view.Click("关机"); err != nil || !app.confirm || app.form.kind != "shutdown" {
		t.Fatal(err, app.confirm, app.form.kind)
	}
}

func TestTableFiltersAndSizing(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	app.client = &recorder{}
	app.synced = time.Now()
	app.data.Terminals = sample()
	app.data.Terminals[1].Inventory.IP = "10.1.2.13"
	app.data.Terminals[2].Inventory.IP = "10.1.2.22"
	view := ui.NewTester(app.view, 820, 600)
	click := func(label string) {
		t.Helper()
		if err := view.Click(label); err != nil {
			t.Fatal(label, err, view.Texts())
		}
	}
	click("全选筛选结果")
	click("IP 范围")
	click("起始IP")
	view.Type("10.1.2.4")
	click("结束IP")
	view.Type("10.1.2.13")
	if view.HasText("设计机") || !view.HasText("备用机") || view.HasText("前台") || len(app.selected) != 1 || !app.selected[2] {
		t.Fatal(view.Texts(), app.selected)
	}
	click("重置")
	click("设备IP")
	click("设备IP")
	first, ok := view.Find("前台")
	last, found := view.Find("设计机")
	if !ok || !found || first.Y >= last.Y {
		t.Fatal(first, last, app.filter)
	}
	click("IP 范围")
	for _, width := range []int{820, 1070, 1150, 1230, 1260, 1280, 1440} {
		view.SetSize(width, 600)
		for _, label := range []string{"共 3 台，已选 0 台", "导出列表", "指令 前台", "详情"} {
			box, ok := view.Find(label)
			if !ok || box.X+box.W > float32(width)-14 || box.H > 34 {
				t.Fatalf("%d: %s %+v", width, label, box)
			}
		}
	}
}

func TestDevicePreview(t *testing.T) {
	path := os.Getenv("CLUSTER_PREVIEW_PNG")
	if path == "" {
		t.Skip("optional local preview")
	}
	app := newDesktop(t.Context(), "test")
	app.client = &recorder{}
	app.synced = time.Now()
	app.local = true
	for index, name := range []string{"教师机", "学生机-01", "学生机-02", "学生机-03", "学生机-04", "学生机-05", "学生机-06"} {
		group := "计算机教室"
		if index == 0 {
			group = "教师办公"
		}
		device := fleet.Terminal{ID: int64(index + 1), Name: name, Group: group, Online: index != 4, LastSeen: app.synced, Inventory: fleet.Inventory{IP: "192.168.10.1" + string(rune('1'+index)), Version: "Windows 11", AgentVersion: "1.0.0"}}
		device.Inventory.OS, device.Inventory.AgentVersion, device.InstanceID = "windows", "1.2.0", "win-lab"
		device.Inventory.DeviceType, device.Inventory.IPMode = "物理机", "自动"
		if device.Online {
			device.Inventory.PublicConnection = "已连接"
		}
		if index == 2 || index == 5 {
			device.Inventory.OS, device.Inventory.Version, device.InstanceID = "linux", "Debian 13", "linux-lab"
			device.Inventory.DeviceType, device.Inventory.IPMode = "TCI", "手动"
		}
		device.Systems = []fleet.System{{ID: device.InstanceID, Name: device.Inventory.Version, OS: device.Inventory.OS, Revision: "V1 r3", Mode: "restore"}}
		if index == 0 || index == 3 {
			device.Inventory.OS, device.Inventory.Version, device.Inventory.AgentVersion, device.InstanceID = "cloudos", "CloudOS", "cloudos-fleet/1", "cloudos"
			device.Inventory.CloudOSVersion, device.Inventory.DeviceType, device.Inventory.IPMode = "1.0.14", "TCI", "手动"
		}
		app.data.Terminals = append(app.data.Terminals, device)
	}
	app.selected[3] = true
	for _, width := range []int{820, 1070, 1230, 1280, 1440} {
		app.filter = filter{byIP: width != 820, first: "192.168.10.1", last: "192.168.10.254", status: "全部状态", group: "全部分组", sortBy: "设备IP"}
		view := ui.NewTester(app.view, width, 740)
		output := path
		if width != 1280 {
			output = fmt.Sprintf("%s-%d.png", strings.TrimSuffix(path, ".png"), width)
		}
		savePreview(t, output, view)
	}
}

func savePreview(t *testing.T, path string, view *ui.Tester) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, view.Image()); err != nil {
		t.Fatal(err)
	}
}

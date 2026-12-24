package main

import (
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestAboutModalFlow(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	app.client = &recorder{}
	app.local = true
	view := ui.NewTester(app.view, 1280, 820)

	if app.showAbout || view.HasText("关于管理端") {
		t.Fatal("about dialog should start closed")
	}
	if err := view.Click("关于"); err != nil {
		t.Fatalf("click open button: %v", err)
	}
	if !app.showAbout || !view.HasText("关于管理端") || !view.HasText("检查更新") {
		t.Fatalf("about modal content missing: open=%v texts=%v", app.showAbout, view.Texts())
	}

	// 占位按钮不应关闭弹窗或触发打开链接。
	if err := view.Click("检查更新"); err != nil {
		t.Fatalf("click placeholder update: %v", err)
	}
	if !app.showAbout || len(view.OpenedURLs()) != 0 {
		t.Fatalf("placeholder update button side effect: open=%v urls=%v", app.showAbout, view.OpenedURLs())
	}

	if path := os.Getenv("MANAGER_ABOUT_PNG"); path != "" {
		savePreview(t, path, view)
	}

	if err := view.Click(developerJiuName); err != nil {
		t.Fatalf("click developer Jiu: %v", err)
	}
	if err := view.Click(developerTeamName); err != nil {
		t.Fatalf("click developer Team: %v", err)
	}
	opened := view.OpenedURLs()
	if !slices.Contains(opened, developerJiuURL) || !slices.Contains(opened, developerTeamURL) {
		t.Fatalf("developer links not opened: %v", opened)
	}

	view.FailOpenURL(errors.New("无法打开浏览器"))
	if err := view.Click(developerJiuName); err != nil {
		t.Fatalf("click developer with failing shell: %v", err)
	}
	if app.aboutError != "无法打开浏览器" {
		t.Fatalf("expected modal error message, got %q", app.aboutError)
	}

	if err := view.Click("关闭"); err != nil {
		t.Fatalf("click close: %v", err)
	}
	if app.showAbout || view.HasText("关于管理端") {
		t.Fatalf("about modal did not close")
	}
}

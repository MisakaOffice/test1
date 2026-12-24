package main

import (
	"net/netip"
	"os"
	"testing"
	"time"

	"clouddesktop/cluster/desktop/netboot"
	"clouddesktop/shared/discovery"
	"github.com/egoist/mygo/ui"
)

func TestNetworkToolsWithoutSelection(t *testing.T) {
	for _, width := range []int{820, 1280} {
		app := newDesktop(t.Context(), "test")
		app.client = &recorder{}
		app.synced = time.Now()
		view := ui.NewTester(app.view, width, 600)
		click := func(label string) {
			t.Helper()
			if err := view.Click(label); err != nil {
				t.Fatal(width, err, view.Texts())
			}
		}
		click("主动发现")
		if !view.HasText("开始发现") {
			t.Fatal(view.Texts())
		}
		app.network.peers = []discovery.Peer{{Name: "测试终端", IP: "192.168.10.11", Kind: "CloudOS"}}
		view.Frame()
		if !view.HasText("测试终端") || len(app.data.Terminals) != 0 {
			t.Fatal(view.Texts())
		}
		click("关闭")
		click("一键部署")
		if !view.HasText("ProxyDHCP") || !view.HasText("选择 ISO") || app.network.canStart() {
			t.Fatal(view.Texts())
		}
		link := netboot.Link{Index: 1, Name: "测试网卡", Prefix: netip.MustParsePrefix("192.168.1.3/24")}
		app.network.links = []netboot.Link{link}
		app.network.choice = link.String()
		app.network.path = "sample.iso"
		if !app.network.canStart() {
			t.Fatal("valid choice rejected")
		}
		if path := os.Getenv("CLUSTER_DEPLOY_PNG"); path != "" && width == 1280 {
			app.network.path = "cloudos-live-amd64-pxe-1.1.0.iso"
			app.network.problem = ""
			view.SetSize(1280, 740)
			view.Frame()
			savePreview(t, path, view)
		}
		app.network.links = nil
		if app.network.canStart() {
			t.Fatal("stale selection accepted")
		}
		click("关闭")
	}
}

package main

import (
	"context"
	"flag"
	"log"
	"os"
	"path/filepath"

	"clouddesktop/cluster/manager"
	"clouddesktop/desktop-ui"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	desktopui.PrepareRenderer()
	base, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	dir := flag.String("dir", filepath.Join(base, "CloudDesktop", "cluster"), "独立服务配置及数据目录")
	server := flag.String("server", "", "远程管理地址，令牌从 CLUSTER_TOKEN 读取或在连接设置中输入")
	flag.Parse()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := newDesktop(ctx, *dir)
	app.startup(*server, os.Getenv("CLUSTER_TOKEN"))
	app.open = func(lifetime context.Context, address, token string) (service, string, error) {
		var client *manager.Client
		var err error
		if address == "" {
			client, err = manager.Standalone(lifetime, *dir)
		} else {
			client, err = manager.New(address, token)
		}
		if err != nil {
			return nil, "", err
		}
		return client, client.URL, nil
	}
	mygo.App.WhenReady(func() {
		mygo.Theme.SetSource(mygo.ThemeLight)
		mygo.NewWindow(mygo.WindowOptions{Title: "云桌面控制台 · CloudOS 管理端", Width: 1280, Height: 820, MinWidth: 820, MinHeight: 600,
			Content: ui.View(app.view),
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

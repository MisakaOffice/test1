package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"clouddesktop/cluster/manager"
)

func main() {
	dir := flag.String("dir", "/var/lib/cloudos-cluster", "集群数据目录")
	initOnly := flag.Bool("init", false, "生成或检查 cluster.json 后退出")
	backup := flag.String("backup", "", "备份 SQLite 至新文件后退出")
	flag.Parse()
	if *backup != "" {
		if err := manager.Backup(*dir, *backup); err != nil {
			log.Fatal(err)
		}
		return
	}
	config, err := manager.Load(*dir)
	if err != nil {
		log.Fatal(err)
	}
	if *initOnly {
		log.Printf("配置就绪：%s/cluster.json，请限制访问权限", *dir)
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	server, err := manager.StartWithDiscovery(ctx, *dir, config)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("CloudOS Cluster %s", server.URL)
	<-server.Done()
}

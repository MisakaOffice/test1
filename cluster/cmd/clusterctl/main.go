package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"clouddesktop/cluster/manager"
	"clouddesktop/shared/fleet"
)

const usage = `clusterctl <操作> [参数]   通过 CLUSTER_TOKEN 或 -token-file 提供凭据
  status | watch                          快照 / WebSocket 实时状态
  notify | assist -ids 1,2 -message 内容   通知 / 请求人工协助
  shutdown | reboot -ids 1 -minutes 5 -confirm
  wake | cancel_shutdown -ids 1,2 -confirm
  pair | revoke -ids 1 -os windows -instance win -confirm
  enter_cloudos -ids 1,2 -confirm
  boot_system -ids 1,2 -alias office -mode restore|persist -confirm
  lan-plan -source 1 -instance main -ids 2,3    只读预检同传角色
  lan-prepare -source 1 -instance main -ids 2,3 -digest 预检摘要 -confirm
                                             仅准备角色，未开始发送或安装
  cancel | acknowledge -job 42 -confirm   取消未下发步骤 / 核对未知结果后解锁
  rename | group -ids 1 -value 名称
  remove -ids 1 -confirm
  -url 默认读取 CLUSTER_URL 或 http://127.0.0.1:9843`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(out, usage)
		return nil
	}
	operation := args[0]
	flags := flag.NewFlagSet("clusterctl", flag.ContinueOnError)
	address := flags.String("url", os.Getenv("CLUSTER_URL"), "服务地址")
	file := flags.String("token-file", "", "只含令牌的文件")
	ids := flags.String("ids", "", "终端编号，逗号分隔")
	job := flags.Int64("job", 0, "任务编号")
	source := flags.Int64("source", 0, "同传源设备编号")
	digest := flags.String("digest", "", "同传预检摘要")
	value := flags.String("value", "", "名称或分组")
	message := flags.String("message", "", "通知或邀请消息")
	minutes := flags.Int("minutes", 1, "延迟分钟数 1–60")
	confirm := flags.Bool("confirm", false, "确认绑定、切换、电源或移除操作")
	instance := flags.String("instance", "", "本机实例 ID")
	system := flags.String("os", "", "cloudos、windows 或 linux")
	alias := flags.String("alias", "", "跨设备统一别名")
	mode := flags.String("mode", "", "restore 或 persist")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(usage)
	}
	if *address == "" {
		*address = "http://127.0.0.1:9843"
	}
	token := os.Getenv("CLUSTER_TOKEN")
	if *file != "" {
		data, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(data))
	}
	client, err := manager.New(*address, token)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	switch operation {
	case "status":
		state, err := client.Snapshot(ctx)
		if err != nil {
			return err
		}
		return encoder.Encode(state)
	case "watch":
		return client.Watch(ctx, func(state fleet.Snapshot) { encoder.Encode(state) })
	case "cancel", "acknowledge":
		if !*confirm || *job <= 0 {
			return errors.New("请先核对任务并提供 -job 和 -confirm")
		}
		return client.Resolve(ctx, *job, operation)
	case "wake", "reboot", "shutdown", "cancel_shutdown", "remove", "pair", "revoke", "boot_system", "enter_cloudos":
		if !*confirm {
			return errors.New("请核对终端，必要时先保存工作；确认后加 -confirm")
		}
	case "group", "rename", "assist", "notify", "lan-plan", "lan-prepare":
	default:
		return errors.New(usage)
	}
	cmd := fleet.Command{Type: operation, Payload: fleet.Payload{Message: *message}}
	for _, raw := range strings.Split(*ids, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 {
			return errors.New("无效的 -ids")
		}
		cmd.IDs = append(cmd.IDs, id)
	}
	switch operation {
	case "lan-plan", "lan-prepare":
		if *source <= 0 || strings.TrimSpace(*instance) == "" {
			return errors.New("请指定源设备 -source、源实例 -instance 和接收设备 -ids")
		}
		request := fleet.LANRequest{SourceID: *source, InstanceID: *instance, IDs: cmd.IDs}
		var plan fleet.LANPlan
		if operation == "lan-plan" {
			plan, err = client.PlanLAN(ctx, request)
		} else {
			if !*confirm || strings.TrimSpace(*digest) == "" {
				return errors.New("请核对 lan-plan 结果并提供 -digest 和 -confirm")
			}
			request.Digest = *digest
			plan, err = client.PrepareLAN(ctx, request)
		}
		if err != nil {
			return err
		}
		return encoder.Encode(plan)
	case "pair", "revoke":
		if len(cmd.IDs) != 1 || *instance == "" || *system == "" {
			return errors.New("请指定单台设备、-instance 和 -os")
		}
		request := fleet.PairRequest{ID: cmd.IDs[0], InstanceID: *instance, OS: *system}
		if operation == "revoke" {
			return client.Revoke(ctx, request)
		}
		code, err := client.Pair(ctx, request)
		if err != nil {
			return err
		}
		return encoder.Encode(code)
	case "boot_system":
		if strings.TrimSpace(*alias) == "" || (*mode != "restore" && *mode != "persist") {
			return errors.New("请指定 -alias 和 -mode restore 或 persist")
		}
		cmd.Payload = fleet.Payload{Alias: strings.TrimSpace(*alias), Mode: *mode}
	case "rename", "group", "remove":
		if len(cmd.IDs) != 1 {
			return errors.New("一次编辑一台终端")
		}
		state, err := client.Snapshot(ctx)
		if err != nil {
			return err
		}
		for _, terminal := range state.Terminals {
			if terminal.ID != cmd.IDs[0] {
				continue
			}
			edit := fleet.Edit{ID: terminal.ID, Name: terminal.Name, Group: terminal.Group, Remove: operation == "remove"}
			if operation == "rename" {
				edit.Name = *value
			}
			if operation == "group" {
				edit.Group = *value
			}
			return client.Edit(ctx, edit)
		}
		return errors.New("终端不存在")
	case "reboot", "shutdown":
		if *minutes < 1 || *minutes > 60 {
			return errors.New("延迟须为 1–60 分钟")
		}
		cmd.Payload.DelaySeconds = *minutes * 60
	}
	return client.Dispatch(ctx, cmd)
}

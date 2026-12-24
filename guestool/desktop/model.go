package main

import (
	"context"
	"errors"
	"time"

	"clouddesktop/shared/fleet"
)

type services struct {
	status    func(context.Context) (fleet.LocalStatus, error)
	configure func(context.Context, fleet.Settings) error
	respond   func(context.Context, int64, string) error
	available func() bool
	launch    func() error
}

func (client services) decide(ctx context.Context, id int64, decision string) error {
	if id <= 0 || ctx.Err() != nil {
		return errors.New("请求已失效，请刷新后重试。")
	}
	switch decision {
	case "accept":
		if !client.available() {
			return errors.New("未检测到系统协助工具，未接受请求。")
		}
		if err := client.launch(); err != nil {
			return errors.New("系统协助工具启动失败，未接受请求。")
		}
	case "reject", "end":
	default:
		return errors.New("不支持的协助操作。")
	}
	if err := client.respond(ctx, id, decision); err != nil {
		if decision == "accept" {
			return errors.New("工具已打开，但服务未确认回执。请关闭工具并检查请求状态。")
		}
		return errors.New("服务未确认操作，请刷新请求状态。")
	}
	return nil
}

type desktop struct {
	page       string
	snapshot   fleet.LocalStatus
	updated    time.Time
	problem    error
	draft      fleet.Settings
	dirty      bool
	advanced   bool
	secretKey  int
	available  bool
	guidance   string
	busy       bool
	refreshing bool
	feedback   string
	failed     bool
	query      string
	tray       bool
	refresh    func()
	save       func(fleet.Settings)
	answer     func(int64, string)
}

func (state *desktop) connected() bool {
	return state.problem == nil && !state.updated.IsZero()
}

func (state *desktop) online() bool {
	return state.connected() && state.snapshot.Terminal.Online
}

func (state *desktop) connectionLabel() string {
	switch {
	case !state.connected():
		return "本地服务未连接"
	case state.online():
		return "管理端在线"
	case state.snapshot.Terminal.LANStatus != "":
		return state.snapshot.Terminal.LANStatus
	case state.snapshot.Terminal.ID == 0:
		return "尚未绑定"
	default:
		return "正在重连管理端"
	}
}

func (state *desktop) hideAdvanced() {
	state.advanced = false
	state.secretKey++
	state.draft.EnrollmentToken = ""
	state.draft.ServerURL = state.snapshot.ServerURL
	state.dirty = state.draft.Name != state.snapshot.Terminal.Name || state.draft.AllowPower != state.snapshot.AllowPower
}

func (state *desktop) resetDraft() {
	state.draft = fleet.Settings{
		ServerURL:  state.snapshot.ServerURL,
		Name:       state.snapshot.Terminal.Name,
		AllowPower: state.snapshot.AllowPower,
	}
	state.dirty = false
}

func (state *desktop) receive(status fleet.LocalStatus, err error) []fleet.Task {
	state.problem = err
	if err != nil {
		return nil
	}
	previous := make(map[int64]string, len(state.snapshot.Tasks))
	initial := state.updated.IsZero() || status.ServerURL != state.snapshot.ServerURL
	if !initial {
		for _, task := range state.snapshot.Tasks {
			previous[task.ID] = task.Status
		}
	}
	var alerts []fleet.Task
	for _, task := range status.Tasks {
		if task.ID <= 0 || previous[task.ID] == task.Status {
			continue
		}
		if task.Type == "assist" && task.Status == "running" ||
			!initial && task.Type == "notify" && task.Status == "success" {
			alerts = append(alerts, task)
		}
	}
	state.snapshot, state.updated = status, time.Now()
	if !state.dirty {
		state.resetDraft()
	} else if !state.advanced {
		state.draft.ServerURL = status.ServerURL
	}
	return alerts
}

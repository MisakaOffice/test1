package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type service interface {
	Snapshot(context.Context) (fleet.Snapshot, error)
	Dispatch(context.Context, fleet.Command) error
	Edit(context.Context, fleet.Edit) error
}

func (form draft) submit(ctx context.Context, client service) error {
	if form.resolving() {
		resolver, ok := client.(resolutionService)
		if !ok {
			return errors.New("当前服务不支持任务处理")
		}
		if err := form.validateResolution([]fleet.Task{form.job}); err != nil {
			return err
		}
		return resolver.Resolve(ctx, form.job.ID, form.kind)
	}
	if form.kind == "rename" || form.kind == "remove" || form.kind == "group" {
		edits, err := form.edits()
		if err != nil {
			return err
		}
		for index, edit := range edits {
			if err := client.Edit(ctx, edit); err != nil {
				return fmt.Errorf("已完成 %d/%d，终端 #%d：%w", index, len(edits), edit.ID, err)
			}
		}
		return nil
	}
	command, err := form.command()
	if err != nil {
		return err
	}
	return client.Dispatch(ctx, command)
}

type desktop struct {
	ctx                           context.Context
	client                        service
	open                          func(context.Context, string, string) (service, string, error)
	stop                          context.CancelFunc
	dir, endpoint, address, token string
	local, busy                   bool
	advanced                      bool
	retry                         *connectionTarget
	connectionError               string
	onboarding                    pendingPanel
	done                          chan func()
	data                          fleet.Snapshot
	synced, next                  time.Time
	problem, notice, syncError    string
	hint                          string
	page                          string
	filter                        filter
	selected                      map[int64]bool
	focus                         int64
	form                          draft
	pairCode                      fleet.PairCode
	pairTarget                    fleet.PairRequest
	showCode                      bool
	showAbout                     bool
	aboutError                    string
	confirm, detail               bool
	validation                    string
	rows, history                 ui.ListState
	historyQuery                  string
	network                       networkTools
	images                        imagePanel
	lan                           lanReview
}

func newDesktop(ctx context.Context, dir string) *desktop {
	return &desktop{ctx: ctx, dir: dir, done: make(chan func(), 1), page: "终端管理", filter: filter{status: "全部状态", group: "全部分组"}, selected: make(map[int64]bool)}
}

func (app *desktop) run(ctx *ui.Context, work func(context.Context) func()) {
	app.busy = true
	go func() {
		request, cancel := context.WithTimeout(app.ctx, 20*time.Second)
		defer cancel()
		app.done <- work(request)
		ctx.Invalidate()
	}()
}

type connectionTarget struct {
	address, token string
}

const reconnectInterval = 5 * time.Second

func (app *desktop) startup(address, token string) {
	app.address = strings.TrimSpace(address)
	if app.address == "" {
		token = ""
	} else if strings.TrimSpace(token) == "" {
		app.page, app.advanced = "连接设置", true
		return
	}
	app.retry = &connectionTarget{address: app.address, token: strings.TrimSpace(token)}
}

func (app *desktop) connect(ctx *ui.Context, local bool) {
	if app.busy {
		return
	}
	address, token := strings.TrimSpace(app.address), strings.TrimSpace(app.token)
	app.retry, app.token, app.connectionError = nil, "", ""
	app.problem, app.notice, app.hint = "", "", ""
	if local {
		if app.local && app.client != nil {
			app.refresh(ctx, nil)
			return
		}
		address, token = "", ""
	} else if address == "" || token == "" {
		app.connectionError = "请输入管理服务地址和访问令牌"
		return
	}
	target := &connectionTarget{address: address, token: token}
	if app.client == nil {
		app.retry = target
	}
	app.attempt(ctx, target, false)
}

func (app *desktop) attempt(ctx *ui.Context, target *connectionTarget, automatic bool) {
	app.run(ctx, func(request context.Context) func() {
		lifetime, cancel := context.WithCancel(app.ctx)
		client, endpoint, err := app.open(lifetime, target.address, target.token)
		var data fleet.Snapshot
		if err == nil {
			data, err = client.Snapshot(request)
		}
		if err != nil {
			cancel()
		}
		return func() {
			if automatic && (app.retry != target || app.advanced) {
				cancel()
				return
			}
			if err != nil {
				app.connectionError = "连接失败：" + err.Error()
				if app.client == nil {
					app.next = time.Now().Add(reconnectInterval)
				}
				return
			}
			if app.stop != nil {
				app.stop()
			}
			app.stop, app.client, app.endpoint, app.local = cancel, client, endpoint, target.address == ""
			app.retry, app.advanced, app.connectionError = nil, false, ""
			app.onboarding = pendingPanel{}
			app.page, app.historyQuery = "终端管理", ""
			app.filter = filter{status: "全部状态", group: "全部分组"}
			app.focus, app.confirm, app.detail = 0, false, false
			app.form = draft{}
			app.images = imagePanel{}
			clear(app.selected)
			app.accept(data)
		}
	})
}

func (app *desktop) accept(data fleet.Snapshot) {
	if app.syncError != "" {
		app.connectionError = ""
	}
	app.onboarding.update(data)
	if app.images.source.device.ID != 0 {
		if !app.images.validSource(data.Terminals) {
			app.images = imagePanel{}
			app.problem = "映像源已离线、受阻或发生变化，计划已清空，请重新选择源系统。"
		} else {
			app.images.retainTargets(app.data.Terminals, data.Terminals)
		}
	}
	app.data, app.synced, app.syncError = data, time.Now(), ""
	interval := refreshInterval
	for _, task := range data.Tasks {
		switch {
		case activeTask(task.Status) && app.synced.Sub(task.CreatedAt) < 8*time.Second:
			interval = 300 * time.Millisecond
		case activeTask(task.Status), task.Status == "scheduled" && app.synced.Sub(task.UpdatedAt) < time.Duration(task.Payload.DelaySeconds+60)*time.Second:
			interval = min(interval, 2*time.Second)
		}
	}
	app.next = app.synced.Add(interval)
	app.limitSelection(app.filter.match(data.Terminals))
}

func (app *desktop) limitSelection(rows []fleet.Terminal) {
	keep := make(map[int64]bool)
	for _, id := range targets(rows, app.selected) {
		keep[id] = true
	}
	app.selected = keep
}

func (app *desktop) refresh(ctx *ui.Context, form *draft) {
	if app.busy || app.client == nil {
		return
	}
	client := app.client
	app.run(ctx, func(request context.Context) func() {
		var issue error
		var code fleet.PairCode
		var target fleet.PairRequest
		if form != nil {
			if form.kind == "pair" || form.kind == "revoke" {
				binding, ok := client.(bindingService)
				target, issue = form.pairRequest()
				if !ok {
					issue = errors.New("当前服务不支持实例绑定管理")
				} else if issue == nil {
					if form.kind == "pair" {
						code, issue = binding.Pair(request, target)
						if issue == nil && (code.Code == "" || !code.ExpiresAt.After(time.Now())) {
							issue = errors.New("未收到有效的配对码")
						}
					} else {
						issue = binding.Revoke(request, target)
					}
				}
			} else {
				issue = form.submit(request, client)
			}
		}
		data, err := client.Snapshot(request)
		return func() {
			if form != nil {
				app.problem, app.notice = "", ""
				if issue != nil {
					app.problem = actions[form.kind] + "失败：" + issue.Error()
				} else if form.kind == "pair" {
					app.pairCode, app.pairTarget, app.showCode = code, target, true
				} else if form.kind == "revoke" {
					app.notice = fmt.Sprintf("终端 #%d 已撤销绑定：%s", target.ID, target.InstanceID)
				} else if form.kind == "cancel" {
					app.notice = fmt.Sprintf("已取消排队任务 #%d", form.job.ID)
				} else if form.kind == "acknowledge" {
					app.notice = fmt.Sprintf("任务 #%d 已人工核对并解除阻塞，结果仍未证实", form.job.ID)
				} else if form.imageSource.device.ID != 0 {
					app.notice = fmt.Sprintf("已提交 %d 台目标机返回 CloudOS 的请求，未开始传输，未授权写盘。", len(form.ids))
					for _, id := range form.ids {
						delete(app.images.selected, id)
					}
				} else {
					app.notice = fmt.Sprintf("已提交%s · %d 台终端", actions[form.kind], len(form.ids))
					if switching(form.kind) {
						app.notice += " · 请在任务中心核对逐机验收结果"
					}
					if !form.singleRow {
						for _, id := range form.ids {
							delete(app.selected, id)
						}
					}
				}
			}
			if err != nil {
				app.disconnected(err)
				return
			}
			app.accept(data)
		}
	})
}

func (app *desktop) disconnected(err error) {
	app.syncError = "连接中断，当前为缓存数据，5 秒后自动重试。"
	app.connectionError = err.Error()
	app.next = time.Now().Add(reconnectInterval)
}

func (app *desktop) poll(ctx *ui.Context) {
	select {
	case finish := <-app.done:
		app.busy = false
		app.next = time.Now().Add(refreshInterval)
		finish()
	default:
	}
	if app.busy || app.confirm || app.network.open || app.lan.open || app.ctx.Err() != nil {
		return
	}
	if app.client == nil {
		if app.retry == nil || app.advanced {
			return
		}
		if remaining := time.Until(app.next); remaining > 0 {
			ctx.After(remaining)
		} else {
			app.attempt(ctx, app.retry, true)
		}
		return
	}
	if app.next.IsZero() {
		app.next = app.synced.Add(refreshInterval)
	}
	if remaining := time.Until(app.next); remaining > 0 {
		ctx.After(remaining)
	} else {
		app.refresh(ctx, nil)
	}
}

func (app *desktop) prepare(kind string, rows []fleet.Terminal) {
	var chosen []fleet.Terminal
	for _, terminal := range rows {
		if app.selected[terminal.ID] {
			chosen = append(chosen, terminal)
		}
	}
	app.prepareTargets(kind, chosen, false)
}

func (app *desktop) prepareTargets(kind string, chosen []fleet.Terminal, singleRow bool) {
	form := draft{kind: kind, minutes: "1", mode: "persist", terminals: chosen, singleRow: singleRow, tasks: app.data.Tasks}
	form.fastPower = form.supportsFastPower()
	for _, terminal := range chosen {
		form.ids = append(form.ids, terminal.ID)
	}
	if len(form.ids) == 0 {
		return
	}
	app.hint = ""
	if kind == "rename" {
		form.value = form.terminals[0].Name
	}
	if kind == "group" && len(form.ids) == 1 {
		form.value = form.terminals[0].Group
	}
	app.form, app.confirm, app.validation = form, true, ""
}

func (app *desktop) confirmedDraft() (draft, error) {
	form := app.form
	if app.client == nil || app.syncError != "" {
		return draft{}, errors.New("请先恢复连接并刷新终端列表")
	}
	if form.imageSource.device.ID != 0 {
		if err := app.validateImages(form); err != nil {
			return draft{}, err
		}
	}
	if form.resolving() {
		if _, ok := app.client.(resolutionService); !ok {
			return draft{}, errors.New("当前服务不支持任务处理")
		}
		return form, form.validateResolution(app.data.Tasks)
	}
	if form.kind == "rename" || form.kind == "group" || form.kind == "remove" {
		_, err := form.edits()
		return form, err
	}
	if form.kind == "pair" || form.kind == "revoke" {
		if _, ok := app.client.(bindingService); !ok {
			return draft{}, errors.New("当前服务不支持实例绑定管理")
		}
		_, err := form.pairRequest()
		return form, err
	}
	command, err := form.command()
	form.ids = command.IDs
	form.terminals, form.tasks = nil, nil
	return form, err
}

func (app *desktop) validate() error {
	_, err := app.confirmedDraft()
	return err
}

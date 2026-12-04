package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"clouddesktop/guestool/internal/nativegate"
)

const FactoryBaselineID = "factory-baseline"
const factoryModeFile = "mode.json"

type FactoryController struct {
	DebugImageActions            bool
	Directory, SystemID, Binding string
	StateError                   error
	Versioned                    bool
	RunHelper                    func(context.Context, string) error
	RunVersionHelper             func(context.Context, string) ([]byte, error)
	ConsumeImageGrant            func(string, string) error
	PersistVersionHandoff        func(string, []byte) error
	Reboot                       func(context.Context) error
}

type factoryMode struct {
	SchemaVersion int    `json:"schemaVersion"`
	Binding       string `json:"binding"`
	Mode          string `json:"mode"`
}

func (ctl FactoryController) Do(ctx context.Context, req Request) (Reply, error) {
	if !req.Valid() || ctl.SystemID == "" || ctl.Binding == "" || ctl.Reboot == nil {
		return Reply{}, errors.New("无效的出厂桌面请求或登记")
	}
	if err := ctx.Err(); err != nil {
		return Reply{}, err
	}
	if ctl.Versioned {
		return ctl.doVersioned(ctx, req)
	}
	if req.Action == "desktop-image" {
		return Reply{}, errors.New("本机尚未完成映像基线迁移，请联系管理员")
	}
	if ctl.RunHelper == nil {
		return Reply{}, errors.New("出厂桌面 helper 不可用")
	}
	switch req.Action {
	case "desktop-create", "desktop-rollback":
		return Reply{}, errors.New("出厂桌面不支持创建快照或手动回滚；请选择启动时还原到出厂基线")
	case "desktop-mode":
		if req.Mode == "restore" && req.Snapshot != FactoryBaselineID {
			return Reply{}, errors.New("出厂桌面仅支持还原到不可变的出厂基线")
		}
	}
	reply := Reply{
		SystemID: ctl.SystemID, Mode: "keep", Snapshots: []Snapshot{},
		FactoryBaseline: &FactoryBaseline{ID: FactoryBaselineID, Name: "出厂基线"},
	}
	stateFailure := func(err error) (Reply, error) {
		if req.Action != "desktop-status" {
			return Reply{}, err
		}
		reply.Reason = err.Error()
		return reply, nil
	}
	if ctl.StateError != nil {
		return stateFailure(ctl.StateError)
	}
	state := factoryMode{SchemaVersion: 1, Binding: ctl.Binding, Mode: "keep"}
	var store *storage
	if ctl.Directory != "" {
		var err error
		store, err = openStore(ctl.Directory, ctl.SystemID, ctl.Binding)
		if err != nil {
			return stateFailure(err)
		}
		defer store.root.Close()
		if err = store.loadFactoryMode(&state); err != nil {
			return stateFailure(err)
		}
	} else if req.Action != "desktop-status" {
		return Reply{}, errors.New("出厂桌面的持久模式目录不可用")
	}

	if req.Action == "desktop-mode" {
		if req.Mode == "restore" {
			if err := ctl.RunHelper(ctx, "status"); err != nil {
				return Reply{}, err
			}
			reply.Ready = true
		}
		state.Mode = req.Mode
		if _, err := store.publish(factoryModeFile, state); err != nil {
			return Reply{}, fmt.Errorf("保存出厂桌面启动模式: %w", err)
		}
	}
	reply.Mode = state.Mode
	if state.Mode == "restore" {
		reply.Baseline = FactoryBaselineID
	}
	if req.Action == "desktop-start" {
		if err := ctl.RunHelper(ctx, state.Mode); err != nil {
			return Reply{}, err
		}
		if err := ctl.Reboot(ctx); err != nil {
			return Reply{}, fmt.Errorf("已确认 Windows 为下次启动项，但重启失败；请勿重复点击，先检查电源操作：%w", err)
		}
		reply.Ready = true
	} else if !reply.Ready {
		if err := ctl.RunHelper(ctx, "status"); err != nil {
			reply.Reason = err.Error()
		} else {
			reply.Ready = true
		}
	}
	return reply, nil
}

func (store *storage) loadFactoryMode(state *factoryMode) error {
	file, _, err := store.file(factoryModeFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	const maxSize = 4096
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return err
	}
	var saved factoryMode
	if len(data) > maxSize || nativegate.StrictJSON(data, &saved) != nil || saved.SchemaVersion != 1 || saved.Binding != state.Binding ||
		saved.Mode != "keep" && saved.Mode != "restore" {
		return errors.New("出厂桌面的启动模式已损坏或与当前登记不匹配，请联系管理员")
	}
	*state = saved
	return nil
}

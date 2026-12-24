package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/bootpolicy"
	"clouddesktop/cloudos/core/internal/nativegate"
)

const FactoryBaselineID = "factory-baseline"
const factoryModeFile = "mode.json"
const versionPolicyFile = "boot-policy.json"

type FactoryController struct {
	Directory, SystemID, Binding string
	StateError                   error
	Versioned                    bool
	RunHelper                    func(context.Context, string) error
	RunVersionHelper             func(context.Context, string) ([]byte, error)
	PersistVersionHandoff        func(string, []byte) error
	TakeRepairHandoff            func() (bool, error)
	Reboot                       func(context.Context) error
}

type factoryMode = bootpolicy.Policy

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
		return Reply{}, errors.New("本机尚未完成映像还原点迁移，请联系管理员")
	}
	if ctl.RunHelper == nil {
		return Reply{}, errors.New("出厂桌面 helper 不可用")
	}
	switch req.Action {
	case "desktop-create", "desktop-rollback":
		return Reply{}, errors.New("出厂桌面不支持创建快照或手动回滚；请选择启动时还原到根还原点")
	case "desktop-mode":
		if req.Mode == "restore" && req.Snapshot != FactoryBaselineID {
			return Reply{}, errors.New("出厂桌面仅支持还原到不可变的根还原点")
		}
	}
	reply := Reply{
		SystemID: ctl.SystemID, Mode: "keep", Snapshots: []Snapshot{},
		FactoryBaseline: &FactoryBaseline{ID: FactoryBaselineID, Name: "根还原点"},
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
		if err = store.loadMode(factoryModeFile, &state); err != nil {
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

func (store *storage) loadMode(name string, state *factoryMode) error {
	return store.loadModeBinding(name, state, state.Binding)
}

// RebindFactoryPolicies rewrites the persisted factory boot policies after the
// registered profile (and therefore its binding) legitimately changed, e.g. when
// baseline-compact-base rewrote base.vhdx. Files that do not exist are skipped;
// the mode itself is preserved.
func RebindFactoryPolicies(dir, system, oldBinding, newBinding string) error {
	if dir == "" || oldBinding == "" || newBinding == "" || oldBinding == newBinding {
		return errors.New("出厂桌面策略重新绑定参数无效")
	}
	store, err := openStore(dir, system, newBinding)
	if err != nil {
		return err
	}
	defer store.root.Close()
	return bootpolicy.Rebind(store.root, oldBinding, newBinding)
}

func (store *storage) loadModeBinding(name string, state *factoryMode, binding string) error {
	file, _, err := store.file(name)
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
	if len(data) > maxSize || nativegate.StrictJSON(data, &saved) != nil || saved.SchemaVersion != 1 || saved.Binding != binding ||
		saved.Mode != "keep" && saved.Mode != "restore" {
		return errors.New("出厂桌面的启动模式已损坏或与当前登记不匹配，请联系管理员")
	}
	*state = saved
	return nil
}

package systemcatalog

func (catalog Catalog) Inspect(id string) (System, error) {
	var row System
	if !validHex(id, 16) {
		return row, ErrNotFound
	}
	err := catalog.withStore(false, false, func(store *store, state *state) error {
		if state.Pending != nil && state.Pending.InstanceID == id {
			return ErrBusy
		}
		instance, ok := state.Instances[id]
		if !ok {
			return ErrNotFound
		}
		row = store.inspectSystem(state, instance)
		return nil
	})
	if err == nil && row.InstanceID == "" {
		err = ErrNotFound
	}
	return row, err
}

func (store *store) inspectSystem(state *state, instance Instance) System {
	id := instance.InstanceID
	activity := state.Activities[id].Kind
	row := System{Instance: instance, ActiveID: instance.windowsActiveID(), Activity: activity, Busy: activity != ""}
	backingErr := store.checkArtifacts(store.instanceDir(id), instance, checkLayout)
	switch {
	case backingErr != nil:
		row.BootState, row.BootReason = "backing-invalid", "映像文件缺失、已改变或不再归此实例独占。"
	case state.Pending != nil:
		row.BootState, row.BootReason = "pending", "系统目录有未完成的事务，请先恢复该事务。"
	case row.Busy:
		row.BootState, row.BootReason = "busy", "此系统正在使用中，请在当前操作结束后重新检查。"
	default:
		row.BootState, row.BootReason = "assets-missing", "此实例尚未登记完整的独立原生引导资源。"
		var active, bootConfig bool
		for _, artifact := range instance.Artifacts {
			active = active || artifact.Role == RoleActive
			bootConfig = bootConfig || artifact.Role == RoleBootConfig
		}
		if instance.OSType == "windows" && active && bootConfig {
			row.BootState, row.BootReason = "handoff-unverified", "已登记独立工作盘和启动配置，但尚未验证固件能启动此实例。"
		}
	}
	if err := state.deleteGuard(id); err != nil {
		row.DeleteReason = err.Error()
	} else if backingErr != nil {
		row.DeleteReason = backingErr.Error()
	} else if state.Pending != nil {
		row.DeleteReason = "a catalog transaction must be recovered first"
	} else {
		row.CanDelete = true
	}
	return row
}

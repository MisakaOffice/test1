package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"clouddesktop/cloudos/core/internal/datadisk"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
	cloudruntime "clouddesktop/cloudos/core/internal/runtime"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

const winAttempt = "/run/cloudos-win-start.submitted"

type winStartOps struct {
	check     func(context.Context, string) (string, error)
	available func() error
	claim     func() error
	arm       func(context.Context, string, string, func() error, func() error) error
	reboot    func(context.Context) error
}

func defaultWinStartOps() winStartOps {
	marker := p3Marker(winAttempt)
	return winStartOps{
		check: func(ctx context.Context, id string) (string, error) {
			if handled, mode, err := useReadyBoot(ctx, id, "check"); handled || err != nil {
				return mode, err
			}
			return factorynative.CheckWindowsInstanceStart(ctx, id)
		},
		available: marker.available,
		claim:     marker.claim,
		arm: func(ctx context.Context, id, mode string, available, claim func() error) error {
			if handled, _, err := useReadyBoot(ctx, id, mode); handled || err != nil {
				return err
			}
			return factorynative.ArmWindowsInstanceStart(ctx, id, mode, available, claim)
		},
		reboot: scheduleFastReboot,
	}
}

func (ops winStartOps) run(ctx context.Context, op string, args map[string]json.RawMessage) (any, error) {
	id, err := maintenanceText(args, "instanceId")
	if err != nil || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
		return nil, errors.New("请选择有效的 Windows 实例")
	}
	if err := ops.available(); err != nil {
		return nil, err
	}
	switch op {
	case "pool-win-check":
		if len(args) != 1 {
			return nil, errors.New("Windows 启动检查参数无效")
		}
		mode, err := ops.check(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("Windows 实例启动检查未通过：%w", err)
		}
		if mode != "restore" && mode != "persist" {
			return nil, errors.New("未能确认 Windows 实例的启动模式")
		}
		return map[string]string{"instanceId": id, "status": "checked", "defaultMode": mode}, nil
	case "pool-win-start":
		mode, modeErr := maintenanceText(args, "mode")
		if len(args) != 2 || modeErr != nil || (mode != "restore" && mode != "persist") {
			return nil, errors.New("请选择还原或不还原启动模式")
		}
		claimed := false
		err := ops.arm(ctx, id, mode, ops.available, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := ops.claim(); err != nil {
				return err
			}
			claimed = true
			return nil
		})
		if !claimed && ops.available() == nil {
			if err == nil {
				err = errors.New("缺少一次性启动交接确认")
			}
			return nil, p3NotSubmitted(err)
		}
		if err != nil {
			return nil, fmt.Errorf("未请求重启；请先核对 UEFI BootNext 状态，不要重复提交：%w", err)
		}
		if err := ops.reboot(ctx); err != nil {
			return nil, fmt.Errorf("一次性 UEFI 启动已设置，但重启请求未确认；不要重复提交：%w", err)
		}
		return map[string]string{"instanceId": id, "mode": mode, "status": "reboot-requested"}, nil
	default:
		return nil, errors.New("不支持的 Windows 实例启动操作")
	}
}

var windowsActiveID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func parseWindowsResolution(args map[string]json.RawMessage) (systemcatalog.WindowsResolution, error) {
	id, idErr := maintenanceText(args, "instanceId")
	action, actionErr := maintenanceText(args, "action")
	slot, slotErr := maintenanceText(args, "slot")
	active, activeErr := maintenanceText(args, "activeId")
	var revision *uint64
	if len(args) != 5 || errors.Join(idErr, actionErr, slotErr, activeErr) != nil || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" ||
		!windowsActiveID.MatchString(active) || action != "save" && action != "discard" || slot != "V0" && slot != "V1" ||
		json.Unmarshal(args["revision"], &revision) != nil || revision == nil || *revision > 1<<53-1 || slot == "V1" && *revision == 0 ||
		action == "save" && (slot == "V0" && *revision != 0 || *revision == 1<<53-1) {
		return systemcatalog.WindowsResolution{}, errors.New("无效的 Windows 工作盘、还原点或修订号，请刷新后重新确认")
	}
	return systemcatalog.WindowsResolution{InstanceID: id, Action: action, Slot: slot, Revision: *revision, ActiveID: active}, nil
}

func multiosMediaRequest(ctx context.Context, op string, args map[string]json.RawMessage) (any, bool, error) {
	switch op {
	case "pool-win-resolve":
		request, err := parseWindowsResolution(args)
		if err != nil {
			return nil, true, err
		}
		row, err := factorynative.ResolveWindowsInstanceMode(ctx, request)
		if err != nil {
			return nil, true, err
		}
		if err := factorynative.ClearDefaultBootForInstance(ctx, row.InstanceID); err != nil {
			return nil, true, err
		}
		_ = requestWindowsPrewarm(ctx, row.InstanceID, row.WindowsMode())
		return map[string]any{"instanceId": row.InstanceID, "defaultMode": row.WindowsMode(), "defaultSlot": row.DefaultSlot, "v1Revision": row.V1Revision}, true, nil
	case "pool-win-check", "pool-win-start":
		res, err := defaultWinStartOps().run(ctx, op, args)
		return res, true, err
	case "pool-win-warm":
		id, err := maintenanceText(args, "instanceId")
		if len(args) != 1 || err != nil || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
			return nil, true, errors.New("请选择有效的 Windows 实例")
		}
		if err := requestWindowsPrewarm(ctx, id); err != nil {
			return nil, true, err
		}
		return map[string]string{"instanceId": id, "status": "warming"}, true, nil
	case "pool-cache-repair":
		if len(args) != 0 {
			return nil, true, errors.New("磁盘修复参数无效")
		}
		res, err := defaultCacheRepairOps().run(ctx)
		return res, true, err
	case "pool-win-return":
		id := ""
		if len(args) == 1 {
			var err error
			id, err = maintenanceText(args, "instanceId")
			if err != nil || !recoveryInstanceID.MatchString(id) {
				return nil, true, errors.New("无效的 Windows 实例 ID")
			}
		} else if len(args) != 0 {
			return nil, true, errors.New("启动返回核对参数无效")
		}
		reconciled, err := factorynative.ReconcileWindowsInstanceReturn(ctx, id)
		return map[string]any{"reconciled": reconciled}, true, err
	case "pool-win-mode":
		id, idErr := maintenanceText(args, "instanceId")
		mode, modeErr := maintenanceText(args, "mode")
		if len(args) != 2 || idErr != nil || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" || modeErr != nil || mode != "restore" && mode != "persist" {
			return nil, true, errors.New("请选择有效的 Windows 实例和还原模式")
		}
		if mode == "restore" {
			if err := factorynative.ClearDefaultBootForInstance(ctx, id); err != nil {
				return nil, true, err
			}
		}
		if err := factorynative.SelectWindowsInstanceMode(ctx, id, mode); err != nil {
			return nil, true, err
		}
		_ = requestWindowsPrewarm(ctx, id, mode)
		return map[string]string{"instanceId": id, "defaultMode": mode}, true, nil
	case "pool-win-slot":
		id, idErr := maintenanceText(args, "instanceId")
		slot, slotErr := maintenanceText(args, "slot")
		if len(args) != 2 || idErr != nil || !recoveryInstanceID.MatchString(id) || slotErr != nil || (slot != "V0" && slot != "V1") {
			return nil, true, errors.New("请选择有效的 Windows 实例和默认还原点（V0 或 V1）")
		}
		err := factorynative.SelectWindowsInstanceSlot(ctx, id, slot)
		if err == nil {
			_ = requestWindowsPrewarm(ctx, id)
		}
		return map[string]string{"instanceId": id, "slot": slot}, true, err
	case "pool-p3-layers":
		id, err := maintenanceText(args, "instanceId")
		if len(args) != 1 || err != nil || !recoveryInstanceID.MatchString(id) {
			return nil, true, errors.New("无效的 Linux 实例 ID")
		}
		res, err := factorynative.InspectP3Layers(ctx, id)
		return res, true, err
	case "pool-p3-rename":
		id, idErr := maintenanceText(args, "instanceId")
		name, nameErr := maintenanceText(args, "name")
		if len(args) != 2 || idErr != nil || !recoveryInstanceID.MatchString(id) || nameErr != nil || strings.TrimSpace(name) == "" {
			return nil, true, errors.New("Linux 实例改名参数无效")
		}
		res, err := factorynative.RenameP3Instance(ctx, id, strings.TrimSpace(name))
		return res, true, err
	case "pool-p3-slot":
		id, idErr := maintenanceText(args, "instanceId")
		slot, slotErr := maintenanceText(args, "slot")
		if len(args) != 2 || idErr != nil || !recoveryInstanceID.MatchString(id) || slotErr != nil || (slot != "v0" && slot != "v1") {
			return nil, true, errors.New("请选择有效的 Linux 还原点（v0 或 v1）")
		}
		res, err := factorynative.SelectP3Slot(ctx, id, slot)
		if err == nil {
			err = factorynative.RefreshDefaultBootForLinux(ctx, id)
		}
		return res, true, err
	case "pool-p3-draft":
		id, idErr := maintenanceText(args, "instanceId")
		action, actErr := maintenanceText(args, "action")
		if len(args) != 2 || idErr != nil || !recoveryInstanceID.MatchString(id) || actErr != nil || (action != "begin" && action != "publish" && action != "discard") {
			return nil, true, errors.New("无效的 Linux 更新草稿操作")
		}
		res, err := factorynative.ManageP3Draft(ctx, id, action)
		if err == nil {
			err = factorynative.RefreshDefaultBootForLinux(ctx, id)
		}
		return res, true, err
	case "pool-p3-mode":
		id, idErr := maintenanceText(args, "instanceId")
		mode, modeErr := maintenanceText(args, "mode")
		action := ""
		if _, hasAct := args["action"]; hasAct {
			var aErr error
			action, aErr = maintenanceText(args, "action")
			if aErr != nil {
				return nil, true, aErr
			}
		}
		expected := 2
		if action != "" {
			expected = 3
		}
		if len(args) != expected || idErr != nil || !recoveryInstanceID.MatchString(id) || modeErr != nil || (mode != "restore" && mode != "persist") {
			return nil, true, errors.New("无效的 Linux 启动模式切换参数")
		}
		res, err := factorynative.SwitchP3Mode(ctx, id, mode, action)
		if err == nil {
			err = factorynative.RefreshDefaultBootForLinux(ctx, id)
		}
		return res, true, err
	case "pool-p3-delete":
		id, err := maintenanceText(args, "instanceId")
		if len(args) != 1 || err != nil || !recoveryInstanceID.MatchString(id) {
			return nil, true, errors.New("无效的 Linux 实例 ID")
		}
		if clearErr := factorynative.ClearDefaultBootForInstance(ctx, id); clearErr != nil {
			return nil, true, clearErr
		}
		err = factorynative.DeleteP3Instance(ctx, id)
		return map[string]string{"instanceId": id, "status": "deleted"}, true, err
	case "pool-p3-export", "pool-p3-update-preview":
		id, idErr := maintenanceText(args, "instanceId")
		device, devErr := maintenanceText(args, "device")
		file, fileErr := maintenanceText(args, "file")
		if len(args) != 3 || idErr != nil || !recoveryInstanceID.MatchString(id) || devErr != nil || fileErr != nil {
			return nil, true, errors.New("无效的 Linux 移动盘参数")
		}
		if op == "pool-p3-update-preview" {
			var preview map[string]any
			err := cloudruntime.WithPortablePreviewInput(ctx, device, file, func(reader io.ReaderAt, size int64) error {
				info, err := linuxbundle.Preview(ctx, reader, size)
				if err != nil {
					return err
				}
				return withLinuxMediaInstance(ctx, id, func(root *os.Root, _ linuxstore.Row) error {
					preview, err = linuxUpdatePreview(root, id, info)
					return err
				})
			})
			return preview, true, err
		}
		var bound int64
		err := withLinuxMediaInstance(ctx, id, func(_ *os.Root, row linuxstore.Row) error {
			var err error
			bound, err = linuxbundle.QCOW2SizeBound(row.Members)
			return err
		})
		if err != nil {
			return nil, true, err
		}
		var exported linuxbundle.Info
		err = cloudruntime.WithPortableOutput(ctx, device, file, bound, func(staged string) error {
			out, createErr := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if createErr != nil {
				return createErr
			}
			var expErr error
			exported, expErr = factorynative.ExportP3Bundle(ctx, id, linuxbundle.StagedExport{File: out})
			if expErr == nil {
				expErr = out.Sync()
			}
			return errors.Join(expErr, out.Close())
		})
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"instanceId": id, "file": file, "manifestSha256": exported.HexDigest()}, true, nil
	case "pool-p3-update":
		id, idErr := maintenanceText(args, "instanceId")
		device, devErr := maintenanceText(args, "device")
		file, fileErr := maintenanceText(args, "file")
		approved, appErr := maintenanceText(args, "manifestSha256")
		if len(args) != 4 || idErr != nil || !recoveryInstanceID.MatchString(id) || devErr != nil || fileErr != nil || appErr != nil {
			return nil, true, errors.New("无效的 Linux 同谱系增量更新参数")
		}
		var updated any
		err := cloudruntime.WithPortableInput(ctx, device, file, func(reader io.ReaderAt, size int64) error {
			res, applyErr := factorynative.ApplyP3Incremental(ctx, id, reader, size, approved)
			updated = res
			return applyErr
		})
		return updated, true, err
	case "pool-datadisk-list":
		if len(args) != 0 {
			return nil, true, errors.New("个人数据盘查询不接受额外参数")
		}
		disks, err := factorynative.ListPersonalDataDisks(ctx)
		if disks == nil {
			disks = []datadisk.Disk{}
		}
		return disks, true, err
	case "pool-datadisk-create":
		name, nErr := maintenanceText(args, "name")
		osType, oErr := maintenanceText(args, "osType")
		var capMiB int64
		cErr := json.Unmarshal(args["capacityMiB"], &capMiB)
		if len(args) != 3 || nErr != nil || oErr != nil || cErr != nil || capMiB < 64 || capMiB > (1<<20) {
			return nil, true, errors.New("无效的个人数据盘创建参数（容量需在 64 MiB 到 1 TiB 之间）")
		}
		disk, err := factorynative.CreatePersonalDataDisk(ctx, strings.TrimSpace(name), osType, capMiB*datadisk.MiB)
		return disk, true, err
	case "pool-datadisk-bind", "pool-datadisk-unbind":
		diskID, dErr := maintenanceText(args, "diskId")
		instID, iErr := maintenanceText(args, "instanceId")
		osType, oErr := maintenanceText(args, "osType")
		source := ""
		if _, hasSrc := args["source"]; hasSrc {
			var sErr error
			source, sErr = maintenanceText(args, "source")
			if sErr != nil {
				return nil, true, sErr
			}
		}
		wantLen := 3
		if source != "" {
			wantLen = 4
		}
		if len(args) != wantLen || dErr != nil || iErr != nil || oErr != nil || !recoveryInstanceID.MatchString(diskID) || !recoveryInstanceID.MatchString(instID) {
			return nil, true, errors.New("无效的个人数据盘绑定参数")
		}
		disk, err := factorynative.BindPersonalDataDisk(ctx, diskID, instID, osType, source, op == "pool-datadisk-bind")
		return disk, true, err
	}
	return nil, false, nil
}

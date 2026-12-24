package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/linuxstore"
	cloudruntime "clouddesktop/cloudos/core/internal/runtime"
)

const p3Attempt = "/run/cloudos-p3-start.submitted"

type p3Marker string

func p3NotSubmitted(err error) error {
	return &cloudruntime.Error{Code: "p3-not-submitted", Operation: "未提交一次性启动", Err: err}
}

func (marker p3Marker) available() error {
	if _, err := os.Lstat(string(marker)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("无法确认本次开机尚未提交 Linux 启动；请核对专属环境块，不要重复提交")
	}
	return nil
}

func (marker p3Marker) claim() error {
	file, err := os.OpenFile(string(marker), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("不能独占本次开机的启动请求：%w", err)
	}
	return file.Close()
}

type p3StartOps struct {
	check     func(context.Context, string) error
	checkSlot func(context.Context, string, string) error
	available func() error
	claim     func() error
	arm       func(context.Context, string, string, func() error, func() error) error
	armSlot   func(context.Context, string, string, string, func() error, func() error) error
	reboot    func(context.Context) error
}

func p3StartRequest(ctx context.Context, op string, args map[string]json.RawMessage) (any, error) {
	ops := p3StartOps{
		check:     factorynative.CheckP3Start,
		checkSlot: factorynative.CheckP3StartSlot,
		available: p3Marker(p3Attempt).available,
		claim:     p3Marker(p3Attempt).claim,
		arm:       factorynative.ArmP3Start,
		armSlot:   factorynative.ArmP3StartSlot,
		reboot: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			return exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "reboot").Run()
		},
	}
	return ops.run(ctx, op, args)
}

func (ops p3StartOps) run(ctx context.Context, op string, args map[string]json.RawMessage) (any, error) {
	id, idErr := maintenanceText(args, "instanceId")
	source, sourceErr := maintenanceText(args, "source")
	if idErr != nil || sourceErr != nil || source != "linux-p3" || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
		return nil, errors.New("请选择登记 P3 上的有效 Linux 实例")
	}
	mode := ""
	slot := ""
	if _, hasSlot := args["slot"]; hasSlot {
		var slotErr error
		slot, slotErr = maintenanceText(args, "slot")
		if slotErr != nil || (slot != "v0" && slot != "v1") {
			return nil, errors.New("启动还原点必须是 v0 或 v1")
		}
	}
	expectedCheckArgs := 2
	expectedStartArgs := 3
	if slot != "" {
		expectedCheckArgs++
		expectedStartArgs++
	}
	switch op {
	case "pool-p3-check":
		if len(args) != expectedCheckArgs {
			return nil, errors.New("检查只接受来源、实例 ID 和可选还原点")
		}
	case "pool-p3-start":
		mode, _ = maintenanceText(args, "mode")
		if len(args) != expectedStartArgs || (mode != "restore" && mode != "persist" && mode != "draft") {
			return nil, errors.New("请选择还原、不还原或草稿更新模式")
		}
	default:
		return nil, errors.New("不支持的 Linux 启动操作")
	}
	if err := ops.available(); err != nil {
		return nil, err
	}
	receipt := map[string]string{"source": source, "instanceId": id, "status": "checked"}
	if slot != "" {
		receipt["slot"] = slot
	}
	if op == "pool-p3-check" {
		var checkErr error
		if slot != "" && ops.checkSlot != nil {
			checkErr = ops.checkSlot(ctx, id, slot)
		} else {
			checkErr = ops.check(ctx, id)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(checkErr, linuxstore.ErrPendingTx) {
			receipt["status"] = "recovery-required"
			return receipt, nil
		}
		if checkErr != nil {
			return nil, fmt.Errorf("Linux 启动检查未通过：%w", checkErr)
		}
		return receipt, nil
	}
	claimed := false
	claimFn := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := ops.claim(); err != nil {
			return err
		}
		claimed = true
		return nil
	}
	var err error
	if (slot != "" || mode == "draft") && ops.armSlot != nil {
		err = ops.armSlot(ctx, id, slot, mode, ops.available, claimFn)
	} else {
		err = ops.arm(ctx, id, mode, ops.available, claimFn)
	}
	if !claimed && ops.available() == nil {
		if err == nil {
			err = errors.New("缺少一次性提交回执")
		}
		return nil, p3NotSubmitted(err)
	}
	if err != nil {
		return nil, fmt.Errorf("未请求重启；一次性状态需人工核对，不要重复提交：%w", err)
	}
	if !claimed {
		return nil, errors.New("无法确认一次性提交状态，不请求重启")
	}
	if err := ops.reboot(ctx); err != nil {
		return nil, fmt.Errorf("一次性启动已设置，重启请求未确认；不要重复提交：%w", err)
	}
	receipt["status"], receipt["mode"] = "reboot-requested", mode
	return receipt, nil
}

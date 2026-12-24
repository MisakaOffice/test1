package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
)

type cacheRepairOps struct {
	available func() error
	claim     func() error
	schedule  func(context.Context, func() error) (factorynative.CacheRepairReceipt, error)
	reboot    func(context.Context) error
}

func defaultCacheRepairOps() cacheRepairOps {
	marker := p3Marker(winAttempt)
	return cacheRepairOps{
		available: marker.available,
		claim:     marker.claim,
		schedule:  factorynative.RepairStandaloneCache,
		reboot: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			return exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "reboot").Run()
		},
	}
}

func (ops cacheRepairOps) run(ctx context.Context) (any, error) {
	if err := ops.available(); err != nil {
		return nil, err
	}
	claimed := false
	receipt, err := ops.schedule(ctx, func() error {
		if err := ops.claim(); err != nil {
			return err
		}
		claimed = true
		return nil
	})
	if err != nil {
		if !claimed {
			return nil, fmt.Errorf("未能安排磁盘修复：%w", err)
		}
		return nil, fmt.Errorf("磁盘修复启动项未确认，请勿重复提交：%w", err)
	}
	if !claimed || receipt.Status != "repair-scheduled" {
		return nil, errors.New("缺少磁盘修复的一次性启动确认")
	}
	if err := ops.reboot(ctx); err != nil {
		return nil, fmt.Errorf("磁盘修复已安排，但重启请求未确认；请手动重启：%w", err)
	}
	return map[string]string{"instanceId": receipt.InstanceID, "firmwareEntry": receipt.FirmwareEntry, "status": "reboot-requested"}, nil
}

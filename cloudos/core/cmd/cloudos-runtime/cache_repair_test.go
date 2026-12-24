package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func TestCacheRepairRebootsOnlyAfterClaimedSchedule(t *testing.T) {
	scheduled := factorynative.CacheRepairReceipt{InstanceID: strings.Repeat("a", 32), FirmwareEntry: "Boot0009", Status: "repair-scheduled"}
	for name, test := range map[string]struct {
		schedule  func(context.Context, func() error) (factorynative.CacheRepairReceipt, error)
		reboot    error
		available error
		wantBoot  bool
		wantError string
	}{
		"scheduled": {schedule: func(_ context.Context, claim func() error) (factorynative.CacheRepairReceipt, error) {
			return scheduled, claim()
		}, wantBoot: true},
		"already submitted": {available: errors.New("submitted"), wantError: "submitted"},
		"no receipt": {schedule: func(context.Context, func() error) (factorynative.CacheRepairReceipt, error) {
			return factorynative.CacheRepairReceipt{}, errors.New("没有找到上次启动的 Windows 记录")
		}, wantError: "未能安排磁盘修复"},
		"unclaimed": {schedule: func(context.Context, func() error) (factorynative.CacheRepairReceipt, error) {
			return scheduled, nil
		}, wantError: "一次性启动确认"},
		"firmware failed after claim": {schedule: func(_ context.Context, claim func() error) (factorynative.CacheRepairReceipt, error) {
			return factorynative.CacheRepairReceipt{}, errors.Join(claim(), errors.New("readback"))
		}, wantError: "请勿重复提交"},
		"reboot failed": {schedule: func(_ context.Context, claim func() error) (factorynative.CacheRepairReceipt, error) {
			return scheduled, claim()
		}, reboot: errors.New("denied"), wantBoot: true, wantError: "手动重启"},
	} {
		t.Run(name, func(t *testing.T) {
			booted := false
			ops := cacheRepairOps{
				available: func() error { return test.available },
				claim:     func() error { return nil },
				schedule:  test.schedule,
				reboot:    func(context.Context) error { booted = true; return test.reboot },
			}
			result, err := ops.run(t.Context())
			if booted != test.wantBoot {
				t.Fatalf("reboot requested = %v", booted)
			}
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error = %v; want %q", err, test.wantError)
				}
				return
			}
			reply, ok := result.(map[string]string)
			if err != nil || !ok || reply["status"] != "reboot-requested" || reply["firmwareEntry"] != "Boot0009" {
				t.Fatalf("result = %#v, %v", result, err)
			}
		})
	}
}

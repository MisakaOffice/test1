//go:build !linux

package main

import (
	"clouddesktop/cloudos/core/internal/desktop"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
	"context"
	"errors"
)

func desktopInstalled(_ context.Context, _ string, _ desktop.Request, _ desktop.Progress) (desktop.Reply, error) {
	return desktop.Reply{}, errors.New("请在已登记 Windows 系统的 CloudOS 终端使用此功能。")
}

func installedRepository() (string, error)                             { return layerSystemsDir, nil }
func knownNativeSystems(context.Context) []cloudosruntime.SystemRecord { return nil }
func discoverFactoryNative() (*cloudosruntime.SystemRecord, error)     { return nil, nil }
func renameFactoryNative(string, string) (cloudosruntime.SystemRecord, error) {
	return cloudosruntime.SystemRecord{}, errors.New("请在已登记出厂桌面的 CloudOS 终端重命名系统。")
}
func rejectFactoryCompatibility() error { return nil }
func importToRegisteredStore(ctx context.Context, id, path string) (cloudosruntime.SystemRecord, error) {
	return cloudosruntime.ImportMediaImage(ctx, id, path, layerSystemsDir)
}

func nativeInstalled(_ context.Context, command string, req nativeRequest) (any, error) {
	const reason = "请在已持久安装的 CloudOS 单盘终端上操作；当前不安排重启。"
	if command == "native-status" {
		return nativeReply{Status: "unconfigured", Reason: reason, DataState: "unavailable", SystemID: req.SystemID, Role: req.Role}, nil
	}
	return nil, errors.New(reason)
}

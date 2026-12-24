package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/factorynative"
)

var windowsPoolCapabilities = []string{"pool-deploy-boot", "pool-win-warm", "pool-win-check", "pool-win-start", "pool-win-return", "pool-win-slot", "pool-win-mode", "pool-win-resolve"}

func standaloneWindowsCapabilities(caps []string, assets bool) []string {
	if assets && slices.Contains(caps, "pool-list") && !slices.Contains(caps, "pool-deploy-boot") {
		return append(caps, windowsPoolCapabilities...)
	}
	return caps
}

func installedMaintenanceCapabilities(helper, factory, standalone bool) []string {
	caps := []string{"storage-preview", "default-boot-status", "default-boot-set", "default-boot-clear"}
	if helper {
		caps = append(caps, "systems-list", "systems-rename", "systems-default", "systems-delete")
	}
	if factory {
		caps = append(caps, "factory-rename")
	}
	if (factory && helper) || (!factory && standalone) {
		caps = append(caps, "pool-inventory", "pool-list", "pool-delete", "pool-rename", "pool-devices", "pool-files", "pool-preview", "pool-add")
	}
	if slices.Contains(caps, "pool-list") {
		if standalone && !factory {
			caps = append(caps, linuxPoolCapabilities...)
		}
		caps = append(caps, "pool-recover", "pool-inspect", "pool-datadisk-list", "pool-datadisk-create", "pool-datadisk-bind", "pool-datadisk-unbind")
		if factory {
			caps = append(caps, windowsPoolCapabilities...)
		}
	}
	return caps
}

var linuxPoolCapabilities = []string{"pool-p3-check", "pool-p3-start", "pool-p3-layers", "pool-p3-rename", "pool-p3-slot", "pool-p3-mode", "pool-p3-draft", "pool-p3-delete", "pool-p3-export", "pool-p3-update-preview", "pool-p3-update"}

func installedCapabilities(ctx context.Context, op string) []string {
	info, configErr := os.Lstat(factoryNativeConfigPath)
	factory := configErr == nil && info.Mode().IsRegular()
	standalone := (op == "status" || strings.HasPrefix(op, "pool-")) && errors.Is(configErr, os.ErrNotExist) && factorynative.StandaloneInstancePoolAvailable(ctx)
	caps := installedMaintenanceCapabilities(hasMaintenanceHelper("cloudos-systems"), factory, standalone)
	if !standalone && (op == "status" || op == "pool-cache-repair") && errors.Is(configErr, os.ErrNotExist) && factorynative.StandaloneCacheRepairAvailable(ctx) {
		caps = append(caps, "pool-cache-repair")
	}
	if standalone && (op == "status" || slices.Contains(windowsPoolCapabilities, op)) {
		caps = standaloneWindowsCapabilities(caps, factorynative.StandaloneWindowsAvailable())
	}
	if op == "status" && errors.Is(configErr, os.ErrNotExist) {
		if policy, err := os.Lstat(lanFirstInstallPolicyPath); err == nil && policy.Mode().IsRegular() {
			caps = append(caps, "lan-windows-first-install")
		}
	}
	if factory && (op == "status" || strings.HasPrefix(op, "pool-p3-")) && factorynative.FactoryLinuxPoolAvailable(ctx) {
		caps = append(caps, linuxPoolCapabilities...)
	}
	return caps
}

func installedMaintenance(ctx context.Context, op string, args map[string]json.RawMessage, caps []string) (any, error) {
	if strings.HasPrefix(op, "default-boot-") {
		return defaultBootMaintenance(ctx, op, args)
	}
	if op == "factory-rename" {
		if len(args) != 2 {
			return nil, errors.New("系统重命名参数无效")
		}
		id, err := maintenanceText(args, "systemId")
		if err != nil || !validNativeID(id) {
			return nil, errors.New("无效的系统标识")
		}
		name, err := maintenanceText(args, "name")
		if err != nil {
			return nil, err
		}
		return renameFactoryNative(id, name)
	}
	if strings.HasPrefix(op, "systems-") {
		verb := strings.TrimPrefix(op, "systems-")
		flags := []string{verb}
		if verb != "list" {
			id, err := maintenanceText(args, "instanceId")
			if err != nil || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(id) {
				return nil, errors.New("无效的系统实例标识")
			}
			flags = append(flags, "--id", id)
			delete(args, "instanceId")
		}
		if verb == "rename" {
			name, err := maintenanceText(args, "name")
			if err != nil {
				return nil, err
			}
			flags = append(flags, "--name", name)
			delete(args, "name")
		}
		if len(args) != 0 {
			return nil, errors.New("系统管理参数无效")
		}
		return maintenanceHelper(context.Background(), "cloudos-systems", flags...)
	}
	if op == "storage-preview" && len(args) == 0 {
		return storagePreview(ctx, slices.Contains(caps, "pool-inventory"))
	}
	return nil, errors.New("目标硬盘已变化，请重新选择")
}

func defaultBootMaintenance(ctx context.Context, op string, args map[string]json.RawMessage) (any, error) {
	switch op {
	case "default-boot-status":
		if len(args) != 0 {
			return nil, errors.New("默认启动状态查询不接受额外参数")
		}
		return factorynative.DefaultBootStatusRead(ctx)
	case "default-boot-set":
		id, idErr := maintenanceText(args, "instanceId")
		kind, kindErr := maintenanceText(args, "kind")
		if len(args) != 2 || idErr != nil || kindErr != nil || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(id) || (kind != "windows" && kind != "linux") {
			return nil, errors.New("无效的默认启动系统参数")
		}
		return factorynative.SetDefaultBoot(ctx, id, kind)
	case "default-boot-clear":
		if len(args) != 0 {
			return nil, errors.New("取消默认启动不接受额外参数")
		}
		return factorynative.ClearDefaultBoot(ctx)
	default:
		return nil, errors.New("不支持的默认启动操作")
	}
}

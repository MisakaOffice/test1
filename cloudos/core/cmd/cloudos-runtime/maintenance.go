package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/nativegate"
)

func maintenanceEnvironment(cmdline, mounts string) string {
	env, _ := maintenanceContext(cmdline, mounts)
	return env
}

func maintenanceContext(cmdline, mounts string) (string, string) {
	if source := disklayout.PXEInstallSource(cmdline, mounts); source != "" {
		return "live", source
	}
	root, medium := "", false
	for _, line := range strings.Split(mounts, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(fs) < 3 {
			continue
		}
		if fields[4] == "/" {
			if root != "" {
				return "unknown", ""
			}
			root = fs[0]
		}
		if fields[4] == "/run/live/medium" || fields[4] == "/lib/live/mount/medium" || fields[4] == "/usr/lib/live/mount/medium" {
			if strings.HasPrefix(fields[2], "0:") || fs[0] == "ramfs" || fs[0] == "tmpfs" {
				return "unknown", ""
			}
			if fields[3] == "/" && slices.Contains(strings.Split(fields[5], ","), "ro") {
				medium = true
			}
		}
	}
	if slices.Contains(strings.Fields(cmdline), "boot=live") {
		if root == "overlay" && medium {
			return "live", maintenanceSource(mounts)
		}
		return "unknown", ""
	}
	if root == "ext4" && !medium {
		return "installed", ""
	}
	return "unknown", ""
}

func maintenanceHelper(ctx context.Context, name string, args ...string) (any, error) {
	cmd := exec.CommandContext(ctx, "/usr/local/libexec/"+name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	data, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return nil, errors.New(strings.TrimSpace(string(exit.Stderr[:min(len(exit.Stderr), 2048)])))
		}
		return nil, err
	}
	if len(data) > 2<<20 || !json.Valid(data) {
		return nil, errors.New("设备维护程序没有返回有效回执")
	}
	return json.RawMessage(data), nil
}

func hasMaintenanceHelper(name string) bool {
	info, err := os.Lstat("/usr/local/libexec/" + name)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0022 == 0 && info.Mode().Perm()&0111 != 0
}

func maintenanceText(args map[string]json.RawMessage, key string) (string, error) {
	var value string
	if err := json.Unmarshal(args[key], &value); err != nil || len(value) == 0 || len(value) > 256 || strings.ContainsAny(value, "\x00\r\n") {
		return "", errors.New("维护操作缺少有效的参数：" + key)
	}
	return value, nil
}

func maintenanceTimeout(op string) time.Duration {
	switch op {
	case "status", "install-preview", "capture-list", "systems-list", "storage-preview", "default-boot-status",
		"pool-inventory", "pool-inspect", "pool-p3-check", "pool-p3-layers", "pool-win-warm", "pool-win-check",
		"pool-datadisk-list", "pool-list", "pool-devices", "pool-files", "pool-preview":
		return 45 * time.Second
	default:
		return 24 * time.Hour
	}
}

func maintenanceRequest(op string, reader io.Reader) (result any, resultErr error) {
	dispatched := false
	if op == "pool-p3-start" {
		defer func() {
			if !dispatched && resultErr != nil && p3Marker(p3Attempt).available() == nil {
				resultErr = p3NotSubmitted(resultErr)
			}
		}()
	}
	data, err := io.ReadAll(io.LimitReader(reader, 8193))
	if err != nil || len(data) > 8192 {
		return nil, errors.New("维护请求超长")
	}
	var args map[string]json.RawMessage
	if nativegate.StrictJSON(data, &args) != nil || args == nil {
		return nil, errors.New("无效维护请求")
	}
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return nil, err
	}
	mountData, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	mounts := string(mountData)
	env, source := maintenanceContext(string(cmdline), mounts)
	ctx, cancel := context.WithTimeout(context.Background(), maintenanceTimeout(op))
	defer cancel()
	if op == "pool-p3-check" {
		defer func() {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				result, resultErr = nil, errors.New("Linux 启动检查超时，请检查磁盘状态后重试。")
			}
		}()
	}
	caps := []string{}
	disks := []maintenanceDisk{}
	switch env {
	case "installed":
		caps = installedCapabilities(ctx, op)
	case "live":
		caps, disks, err = liveCapabilities(ctx, source)
		if err != nil {
			return nil, err
		}
	}
	if op == "status" && len(args) == 0 {
		if env == "live" && source != "" {
			reportPXE(reportURL(string(cmdline)), "ready")
		}
		return map[string]any{"environment": env, "capabilities": caps, "disks": disks}, nil
	}
	if !slices.Contains(caps, op) {
		return nil, errors.New("当前环境不支持这项维护操作")
	}
	if strings.HasPrefix(op, "pool-") {
		dispatched = true
		return instanceMedia(ctx, op, args)
	}
	if env == "installed" {
		return installedMaintenance(ctx, op, args, caps)
	}
	if op == "install-apply" {
		endpoint := reportURL(string(cmdline))
		reportPXE(endpoint, "installing")
		defer func() {
			if resultErr != nil {
				reportPXE(endpoint, "failed")
			} else {
				reportPXE(endpoint, "installed")
			}
		}()
	}
	return liveMaintenance(op, args, source, disks)
}

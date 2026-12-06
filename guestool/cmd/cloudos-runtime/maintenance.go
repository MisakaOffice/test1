package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"clouddesktop/guestool/internal/disklayout"
	"clouddesktop/guestool/internal/factorynative"
	"clouddesktop/guestool/internal/nativegate"
)

func maintenanceEnvironment(cmdline, mounts string) string {
	root, medium := "", false
	for _, line := range strings.Split(mounts, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(fs) < 3 {
			continue
		}
		if fields[4] == "/" {
			if root != "" {
				return "unknown"
			}
			root = fs[0]
		}
		if (fields[4] == "/run/live/medium" || fields[4] == "/lib/live/mount/medium") && fields[3] == "/" && slices.Contains(strings.Split(fields[5], ","), "ro") {
			medium = true
		}
	}
	if slices.Contains(strings.Fields(cmdline), "boot=live") {
		if root == "overlay" && medium {
			return "live"
		}
		return "unknown"
	}
	if root == "ext4" && !medium {
		return "installed"
	}
	return "unknown"
}

func maintenanceSource(mounts string) string {
	for _, candidate := range []string{"/run/cloudos-install-source", "/run/live/rootfs/filesystem.squashfs", "/lib/live/mount/rootfs/filesystem.squashfs"} {
		for _, line := range strings.Split(mounts, "\n") {
			left, right, _ := strings.Cut(line, " - ")
			fields, fs := strings.Fields(left), strings.Fields(right)
			if len(fields) >= 6 && len(fs) >= 1 && fields[3] == "/" && fields[4] == candidate && slices.Contains(strings.Split(fields[5], ","), "ro") && (fs[0] == "squashfs" || fs[0] == "ext4") {
				return candidate
			}
		}
	}
	return ""
}

var maintenanceDiskName = regexp.MustCompile(`^/dev/(sd[a-z]{1,3}|vd[a-z]{1,3}|nvme[0-9]+n[0-9]+|mmcblk[0-9]+)$`)

type maintenanceDisk struct {
	ID             string `json:"id"`
	Model          string `json:"model"`
	Serial         string `json:"serial"`
	SizeBytes      uint64 `json:"sizeBytes"`
	PartitionTable string `json:"partitionTable"`
}

func maintenanceDisks(ctx context.Context) ([]maintenanceDisk, error) {
	data, err := exec.CommandContext(ctx, "/usr/bin/lsblk", "-bdJp", "-o", "NAME,TYPE,MODEL,SERIAL,SIZE,MAJ:MIN,RM,RO,HOTPLUG,TRAN,PTTYPE").Output()
	if err != nil {
		return nil, err
	}
	return maintenanceDiskList(data)
}

func maintenanceDiskList(data []byte) ([]maintenanceDisk, error) {
	var tree struct {
		Blockdevices []struct {
			Name, Type, Model, Serial, Tran, Pttype string
			Size                                    json.Number
			Number                                  string `json:"maj:min"`
			RM, RO, Hotplug                         json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil, err
	}
	disks := []maintenanceDisk{}
	for _, dev := range tree.Blockdevices {
		size, err := strconv.ParseUint(dev.Size.String(), 10, 64)
		if err == nil && size > 0 && maintenanceDiskName.MatchString(dev.Name) && disklayout.InstallDiskCandidate(dev.Type, dev.Number, dev.Tran, dev.RM, dev.Hotplug, dev.RO) {
			disks = append(disks, maintenanceDisk{dev.Name, strings.TrimSpace(dev.Model), strings.TrimSpace(dev.Serial), size, dev.Pttype})
		}
	}
	return disks, nil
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

func installedMaintenanceCapabilities(helper, factory, standalone bool) []string {
	caps := []string{"storage-preview"}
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
		caps = append(caps, "pool-recover")
	}
	return caps
}

func maintenanceRequest(op string, reader io.Reader) (any, error) {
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
	env := maintenanceEnvironment(string(cmdline), mounts)
	source := maintenanceSource(mounts)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	caps := []string{}
	if env == "installed" {
		info, configErr := os.Lstat(factoryNativeConfigPath)
		factory := configErr == nil && info.Mode().IsRegular()
		standalone := (op == "status" || strings.HasPrefix(op, "pool-")) && errors.Is(configErr, os.ErrNotExist) && factorynative.StandaloneInstancePoolAvailable(ctx)
		caps = installedMaintenanceCapabilities(hasMaintenanceHelper("cloudos-systems"), factory, standalone)
	}
	disks := []maintenanceDisk{}
	if env == "live" {
		if hasMaintenanceHelper("cloudos-capture") {
			caps = append(caps, "capture-list", "capture-export")
		}
		if source != "" {
			if disks, err = maintenanceDisks(ctx); err != nil {
				return nil, err
			}
			caps = append(caps, "install-preview", "install-apply")
		}
	}
	if op == "status" && len(args) == 0 {
		return map[string]any{"environment": env, "capabilities": caps, "disks": disks}, nil
	}
	if !slices.Contains(caps, op) {
		return nil, errors.New("当前环境不支持这项维护操作")
	}
	if strings.HasPrefix(op, "pool-") {
		return instanceMedia(context.Background(), op, args)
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
		capacity, err := disklayout.InstalledStorageCapacity(ctx)
		if err == nil && capacity.CurrentVolumeBytes == nil && slices.Contains(caps, "pool-inventory") {
			total, free, probeErr := factorynative.InstancePoolVolumeCapacity(ctx)
			if probeErr == nil && total > 0 && free <= total && total <= capacity.CurrentPartitionBytes {
				capacity.CurrentVolumeBytes = &total
				capacity.VolumeFreeBytes = &free
			}
		}
		return capacity, err
	}
	if op == "capture-list" && len(args) == 0 {
		return maintenanceHelper(context.Background(), "cloudos-capture", "list")
	}
	if op == "capture-export" && len(args) == 3 {
		flags := []string{"export"}
		for _, field := range []struct{ key, flag string }{{"sourceId", "--source-id"}, {"targetId", "--target-id"}, {"name", "--name"}} {
			value, err := maintenanceText(args, field.key)
			if err != nil {
				return nil, err
			}
			flags = append(flags, field.flag, value)
		}
		return maintenanceHelper(context.Background(), "cloudos-capture", flags...)
	}
	var disk, confirmation string
	if json.Unmarshal(args["disk"], &disk) != nil || !slices.ContainsFunc(disks, func(item maintenanceDisk) bool { return item.ID == disk }) {
		return nil, errors.New("目标硬盘已变化，请重新选择")
	}
	flags := []string{"--target", disk, "--source-root", source, "--cloud-gib", "12", "--register-uefi"}
	if raw, ok := args["reserveTailGiB"]; ok {
		var amount uint64
		if string(raw) == "null" || json.Unmarshal(raw, &amount) != nil {
			return nil, errors.New("无效盘尾预留容量")
		}
		flags = append(flags, "--reserve-tail-gib", strconv.FormatUint(amount, 10))
		delete(args, "reserveTailGiB")
	}
	for _, device := range disks {
		if device.ID == disk && device.PartitionTable != "" {
			flags = append(flags, "--erase-existing")
		}
	}
	switch op {
	case "install-preview":
		if len(args) == 1 {
			return maintenanceHelper(context.Background(), "cloudos-install", append([]string{"inspect"}, flags...)...)
		}
	case "install-apply":
		if len(args) == 2 && json.Unmarshal(args["confirmation"], &confirmation) == nil && regexp.MustCompile(`^INSTALL-[a-f0-9]{64}$`).MatchString(confirmation) {
			return maintenanceHelper(context.Background(), "cloudos-install", append(append([]string{"install"}, flags...), "--apply", "--confirm", confirmation)...)
		}
	}
	return nil, fmt.Errorf("%s 参数无效", op)
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"clouddesktop/cloudos/core/internal/disklayout"
)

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

func installSpace(args map[string]json.RawMessage) (uint64, error) {
	raw, ok := args["cloudGiB"]
	if !ok {
		return 12, nil
	}
	var size uint64
	if json.Unmarshal(raw, &size) != nil || size < 12 {
		return 0, errors.New("CloudOS 分区容量至少为 12 GiB，且必须是整数")
	}
	delete(args, "cloudGiB")
	return size, nil
}

func liveCapabilities(ctx context.Context, source string) ([]string, []maintenanceDisk, error) {
	caps := []string{}
	disks := []maintenanceDisk{}
	var err error
	if hasMaintenanceHelper("cloudos-capture") {
		caps = append(caps, "capture-list", "capture-export")
	}
	if source != "" {
		if disks, err = maintenanceDisks(ctx); err != nil {
			return nil, nil, err
		}
		caps = append(caps, "install-preview", "install-apply")
	}
	return caps, disks, nil
}

func liveMaintenance(op string, args map[string]json.RawMessage, source string, disks []maintenanceDisk) (any, error) {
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
	cloudSize, err := installSpace(args)
	if err != nil {
		return nil, err
	}
	flags := []string{"--target", disk, "--source-root", source, "--cloud-gib", strconv.FormatUint(cloudSize, 10), "--register-uefi"}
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

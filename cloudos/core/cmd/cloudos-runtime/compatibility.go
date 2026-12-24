package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

func compatibilityCommand(name string) (any, error) {
	if name == "boot-menu" {
		return map[string]any{"mode": "gui", "message": "CloudOS boot selection is owned by the Electron kiosk"}, nil
	}
	return nil, fmt.Errorf("%s is not implemented by cloudos-runtime; compatibility service must keep the legacy UI wrapper until its Go replacement is available", name)
}

type qcow2Info struct {
	Format      string `json:"format"`
	VirtualSize uint64 `json:"virtual-size,omitempty"`
	ClusterSize uint64 `json:"cluster-size,omitempty"`
}

type qcow2Check struct {
	Format         string `json:"format"`
	Corrupt        bool   `json:"corrupt"`
	Leaks          bool   `json:"leaks"`
	FullyAllocated bool   `json:"fully-allocated,omitempty"`
}

type lsblkDevice struct {
	Name       string          `json:"name"`
	Path       string          `json:"path"`
	Type       string          `json:"type"`
	Size       uint64          `json:"size"`
	Model      string          `json:"model"`
	Serial     string          `json:"serial"`
	Removable  json.RawMessage `json:"rm"`
	Transport  string          `json:"tran"`
	MountPoint string          `json:"mountpoint"`
	Children   []lsblkDevice   `json:"children"`
}

type lsblkResponse struct {
	BlockDevices []lsblkDevice `json:"blockdevices"`
}

func deviceInUse(device lsblkDevice) bool {
	if device.MountPoint != "" {
		return true
	}
	for _, child := range device.Children {
		if deviceInUse(child) {
			return true
		}
	}
	return false
}

func discover() (any, error) {
	return discoverWithFactory(discoverFactoryNative, discoverLegacy)
}

func discoverLegacy() (any, error) {
	runner := cloudosruntime.NewCommandRunner()
	result, err := runner.Run(context.Background(), cloudosruntime.ToolLsblk, "-J", "-b", "-o", "NAME,TYPE,SIZE,MODEL,SERIAL,PATH,MOUNTPOINT,RM,TRAN")
	if err != nil {
		return nil, fmt.Errorf("discover disks: %w", err)
	}
	var response lsblkResponse
	if err := json.Unmarshal([]byte(result.Stdout), &response); err != nil {
		return nil, fmt.Errorf("decode disk inventory: %w", err)
	}
	disks := make([]map[string]any, 0, len(response.BlockDevices))
	for _, disk := range response.BlockDevices {
		if disk.Type != "disk" || disk.Size == 0 || strings.EqualFold(disk.Transport, "usb") {
			continue
		}
		switch strings.Trim(string(disk.Removable), `"`) {
		case "0", "false":
		default:
			continue
		}
		path := disk.Path
		if path == "" {
			path = disk.Name
		}
		disks = append(disks, map[string]any{
			"path": path, "type": disk.Type, "size": disk.Size,
			"model": strings.TrimSpace(disk.Model), "serial": strings.TrimSpace(disk.Serial),
			"in_use": deviceInUse(disk),
		})
	}
	repo, err := installedRepository()
	if err != nil {
		return nil, err
	}
	systems, err := cloudosruntime.ListSystems(repo)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("discover systems: %w", err)
	}
	for _, cached := range knownNativeSystems(context.Background()) {
		exists := false
		for _, saved := range systems {
			if saved.ID == cached.ID {
				exists = true
				break
			}
		}
		if !exists {
			systems = append(systems, cached)
		}
	}
	snapshots, err := cloudosruntime.ListSnapshots("/tci/snapshots")
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("discover snapshots: %w", err)
	}
	return map[string]any{"systems": systems, "snapshots": snapshots, "disks": disks}, nil
}

func listSnapshots(args []string) (any, error) {
	fs := flag.NewFlagSet("list-snapshots", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("snapshot-dir", "/tci/snapshots", "snapshot directory")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cloudosruntime.ListSnapshots(*dir)
}

func diagnostics() (any, error) {
	result, err := discover()
	if err != nil {
		return nil, err
	}
	return map[string]any{"inventory": result, "runtime": "go", "shell": false}, nil
}

func materialize(args []string) (any, error) {
	if err := rejectFactoryCompatibility(); err != nil {
		return nil, err
	}
	fs := flag.NewFlagSet("materialize", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	image := fs.String("image-path", "", "qcow2 image path")
	target := fs.String("target-disk", "", "whole target disk")
	confirm := fs.String("confirm-target-disk", "", "repeat target disk")
	bootMode := fs.String("boot-mode", "UEFI", "boot mode")
	dryRun := fs.Bool("dry-run", true, "do not write disk")
	allow := fs.Bool("allow-destructive", false, "allow destructive write")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *confirm == "" {
		*confirm = *target
	}
	return cloudosruntime.MaterializeQCOW2(context.Background(), cloudosruntime.MaterializeRequest{
		ImagePath: *image, TargetDisk: *target, ConfirmTargetDisk: *confirm, BootMode: *bootMode,
		DryRun: *dryRun, AllowDestructive: *allow,
	})
}

func downloadImage(args []string) (any, error) {
	fs := flag.NewFlagSet("download-image", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	server := fs.String("server", "", "server URL")
	token := fs.String("token", "", "terminal token")
	version := fs.String("version-id", "", "image version ID")
	output := fs.String("output", "", "output path")
	sha := fs.String("sha256", "", "expected SHA256")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cloudosruntime.DownloadImage(context.Background(), cloudosruntime.DownloadRequest{ServerURL: *server, Token: *token, VersionID: *version, Output: *output, SHA256: *sha})
}

func importSystem(args []string) (any, error) {
	fs := flag.NewFlagSet("import-system", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	source := fs.String("source", "", "source qcow2")
	systems := fs.String("systems-dir", "/tci/systems", "systems directory")
	id := fs.String("id", "", "system ID")
	name := fs.String("name", "", "system name")
	osType := fs.String("os-type", "windows", "OS type")
	bootMode := fs.String("boot-mode", "UEFI", "boot mode")
	mode := fs.String("materialization-mode", "disk", "materialization mode")
	sha := fs.String("sha256", "", "expected SHA256")
	setCurrent := fs.Bool("set-current", true, "set current system")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cloudosruntime.ImportQCOW2System(context.Background(), cloudosruntime.ImportSystemRequest{SourceQCOW2: *source, SystemsDir: *systems, SystemID: *id, SystemName: *name, OSType: *osType, BootMode: *bootMode, MaterializationMode: *mode, SHA256: *sha, SetCurrent: *setCurrent})
}

func listSystems(args []string) (any, error) {
	fs := flag.NewFlagSet("list-systems", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("systems-dir", "/tci/systems", "systems directory")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cloudosruntime.ListSystems(*dir)
}

func bootSelect(args []string) (any, error) {
	if err := rejectFactoryCompatibility(); err != nil {
		return nil, err
	}
	fs := flag.NewFlagSet("boot-select", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("systems-dir", "/tci/systems", "systems directory")
	selectID := fs.String("select", "", "system ID")
	target := fs.String("target-disk", "", "target disk for disk mode")
	dryRun := fs.Bool("dry-run", true, "do not write disk")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cloudosruntime.BootMenu(context.Background(), cloudosruntime.BootMenuRequest{SystemsDir: *dir, SelectID: *selectID, TargetDisk: *target, DryRun: *dryRun})
}

func createSnapshot(args []string) (any, error) {
	if err := rejectFactoryCompatibility(); err != nil {
		return nil, err
	}
	fs := flag.NewFlagSet("create-snapshot", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	source := fs.String("source-disk", "", "source whole disk")
	id := fs.String("snapshot-id", "", "snapshot ID")
	parent := fs.String("parent-snapshot", "", "parent snapshot ID")
	dir := fs.String("snapshot-dir", "/tci/snapshots", "snapshot directory")
	dryRun := fs.Bool("dry-run", true, "do not capture")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cloudosruntime.CreateQCOW2Snapshot(context.Background(), cloudosruntime.SnapshotRequest{SourceDisk: *source, SnapshotID: *id, ParentSnapshotID: *parent, SnapshotDir: *dir, DryRun: *dryRun})
}

func validateSnapshotChain(args []string) (any, error) {
	fs := flag.NewFlagSet("validate-snapshot-chain", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("snapshot-dir", "/tci/snapshots", "snapshot directory")
	id := fs.String("snapshot-id", "", "snapshot ID")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if err := cloudosruntime.ValidateSnapshotChain(context.Background(), *dir, *id); err != nil {
		return nil, err
	}
	return map[string]any{"valid": true, "snapshot_id": *id}, nil
}

func restoreSnapshot(args []string) (any, error) {
	if err := rejectFactoryCompatibility(); err != nil {
		return nil, err
	}
	fs := flag.NewFlagSet("restore-snapshot", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	snapshotID := fs.String("snapshot-id", "", "snapshot ID")
	snapshotDir := fs.String("snapshot-dir", "/tci/snapshots", "snapshot directory")
	target := fs.String("target-disk", "", "target disk")
	confirm := fs.String("confirm-target-disk", "", "repeat target disk")
	state := fs.String("state", "", "restore state JSON path")
	dryRun := fs.Bool("dry-run", true, "do not write disk")
	allow := fs.Bool("allow-destructive", false, "allow destructive write")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *confirm == "" {
		*confirm = *target
	}
	return cloudosruntime.RestoreQCOW2Snapshot(context.Background(), cloudosruntime.RestoreSnapshotRequest{
		SnapshotID: *snapshotID, SnapshotDir: *snapshotDir, TargetDisk: *target,
		ConfirmTargetDisk: *confirm, StatePath: *state, DryRun: *dryRun, AllowDestructive: *allow,
	})
}

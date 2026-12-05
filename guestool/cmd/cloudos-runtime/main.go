// Command cloudos-runtime exposes the local CloudOS image and child-disk API.
// It accepts structured arguments only and never invokes a shell.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"clouddesktop/guestool/internal/lancontrol"
	cloudosruntime "clouddesktop/guestool/internal/runtime"
	"clouddesktop/guestool/internal/vhdx"
)

type responseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type responseEnvelope struct {
	Protocol int            `json:"protocol"`
	OK       bool           `json:"ok"`
	Command  string         `json:"command,omitempty"`
	Result   any            `json:"result,omitempty"`
	Error    *responseError `json:"error,omitempty"`
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "internal-lan-worker" {
		if err := lanWorker(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "internal-portable-worker" {
		os.Exit(portableWorker(os.Args[2]))
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWithDesktop(args, stdout, stderr, desktopInstalled)
}

func runWithDesktop(args []string, stdout, stderr io.Writer, installed desktopOperation) int {
	if len(args) == 0 {
		return emitError(stdout, "usage", "a command is required", 2)
	}
	command := args[0]
	var result any
	var err error
	switch command {
	case "maintenance":
		if len(args) != 2 { return emitError(stdout, command, "需要一个维护操作名", 2) }
		result, err = maintenanceRequest(args[1], os.Stdin)
	case "desktop-lan":
		if len(args) != 2 {
			return emitError(stdout, command, "同传命令需要一个操作名", 2)
		}
		var req lancontrol.Request
		req, err = lancontrol.Parse(args[1], os.Stdin)
		if err == nil {
			result, err = runLAN(req)
		}
	case "desktop-portable-devices", "desktop-portable-list", "desktop-portable-export", "desktop-portable-preview", "desktop-portable-import", "desktop-portable-status", "desktop-portable-cancel":
		var req portableRequest
		req, err = parsePortableRequest(command, args[1:])
		if err == nil {
			result, err = runPortableCommand(context.Background(), req)
		}
	case "desktop-status", "desktop-mode", "desktop-create", "desktop-rollback", "desktop-start", "desktop-image":
		result, err = handleDesktop(context.Background(), command, args[1:], stderr, installed)
	case "native-layout", "native-status", "native-prepare", "native-start", "native-reset", "native-data-create", "native-snapshot", "native-publish":
		result, err = handleNative(context.Background(), command, args[1:])
	case "layer-list", "layer-prepare", "layer-publish", "layer-reset", "layer-boot-plan", "layer-stage":
		result, err = handleLayers(context.Background(), command, args[1:])
	case "inspect-qcow2":
		result, err = inspectQCOW2(args[1:])
	case "convert-qcow2-to-vhdx":
		result, err = convertQCOW2ToVHDX(args[1:])
	case "create-child":
		result, err = createChild(args[1:])
	case "verify-child":
		result, err = verifyChild(args[1:])
	case "restore-child":
		result, err = restoreChild(args[1:])
	case "discover":
		result, err = discover()
	case "diagnostics":
		result, err = diagnostics()
	case "materialize":
		result, err = materialize(args[1:])
	case "download-image":
		result, err = downloadImage(args[1:])
	case "import-system":
		result, err = importSystem(args[1:])
	case "list-import-media", "browse-import-media", "import-media-image":
		result, err = handleImportMedia(context.Background(), command, args[1:])
	case "list-systems":
		result, err = listSystems(args[1:])
	case "boot-select":
		result, err = bootSelect(args[1:])
	case "create-snapshot":
		result, err = createSnapshot(args[1:])
	case "validate-snapshot-chain":
		result, err = validateSnapshotChain(args[1:])
	case "restore-snapshot":
		result, err = restoreSnapshot(args[1:])
	case "list-snapshots":
		result, err = listSnapshots(args[1:])
	case "reboot", "shutdown":
		result, err = cloudosruntime.Power(context.Background(), command)
	case "boot-menu":
		result, err = compatibilityCommand("boot-menu")
	case "wait-x":
		if len(args) != 1 {
			return emitError(stdout, command, "wait-x does not accept arguments", 2)
		}
		result, err = runWaitX()
	case "gui":
		result, err = runGUI()
	case "help", "-h", "--help":
		return emitSuccess(stdout, command, map[string]any{"commands": []string{
			"desktop-lan",
			"desktop-portable-devices", "desktop-portable-list", "desktop-portable-export", "desktop-portable-preview", "desktop-portable-import", "desktop-portable-status", "desktop-portable-cancel",
			"desktop-status", "desktop-mode", "desktop-create", "desktop-rollback", "desktop-start", "desktop-image",
			"native-layout", "native-status", "native-prepare", "native-start", "native-reset", "native-data-create", "native-snapshot", "native-publish",
			"discover", "diagnostics", "download-image", "import-system", "list-systems", "boot-select", "materialize", "create-snapshot", "validate-snapshot-chain", "restore-snapshot", "list-snapshots", "reboot", "shutdown",
			"list-import-media", "browse-import-media", "import-media-image",
			"layer-list", "layer-prepare", "layer-publish", "layer-reset", "layer-boot-plan", "layer-stage",
			"inspect-qcow2", "convert-qcow2-to-vhdx", "create-child", "verify-child", "restore-child",
		}})
	default:
		return emitError(stdout, command, fmt.Sprintf("unknown command %q", command), 2)
	}
	if err != nil {
		status := 1
		if errors.Is(err, errNativeArguments) || errors.Is(err, errMediaArguments) || errors.Is(err, errLayerArguments) || strings.Contains(err.Error(), " requires ") {
			status = 2
		}
		var runtimeErr *cloudosruntime.Error
		if errors.As(err, &runtimeErr) && runtimeErr.Code != "" {
			return emitCodedError(stdout, command, runtimeErr.Code, err.Error(), status)
		}
		return emitError(stdout, command, err.Error(), status)
	}
	return emitSuccess(stdout, command, result)
}

func compatibilityCommand(name string) (any, error) {
	if name == "boot-menu" {
		return map[string]any{"mode": "gui", "message": "CloudOS boot selection is owned by the Electron kiosk"}, nil
	}
	return nil, fmt.Errorf("%s is not implemented by cloudos-runtime; compatibility service must keep the legacy UI wrapper until its Go replacement is available", name)
}

func runGUI() (any, error) {
	command := exec.CommandContext(context.Background(), "/usr/bin/electron", "/opt/tci/cloudos/admin-client")
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("electron GUI exited: %w", err)
	}
	return map[string]any{"started": true, "program": "/usr/bin/electron"}, nil
}

func emitSuccess(w io.Writer, command string, result any) int {
	if err := json.NewEncoder(w).Encode(responseEnvelope{Protocol: 1, OK: true, Command: command, Result: result}); err != nil {
		return 1
	}
	return 0
}

func emitError(w io.Writer, command, message string, code int) int {
	return emitCodedError(w, command, "invalid-request", message, code)
}

func emitCodedError(w io.Writer, command, errorCode, message string, code int) int {
	_ = json.NewEncoder(w).Encode(responseEnvelope{
		Protocol: 1,
		Command:  command,
		Error:    &responseError{Code: errorCode, Message: message},
	})
	return code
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

func inspectQCOW2(args []string) (any, error) {
	if len(args) != 1 || args[0] == "" {
		return nil, errors.New("inspect-qcow2 requires exactly one image path")
	}
	path := args[0]
	info, err := cloudosruntime.InspectQCOW2(context.Background(), path)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "info": info}, nil
}

func convertQCOW2ToVHDX(args []string) (any, error) {
	fs := flag.NewFlagSet("convert-qcow2-to-vhdx", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	input := fs.String("input", "", "source qcow2 path")
	output := fs.String("output", "", "destination VHDX path")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *input == "" || *output == "" || fs.NArg() != 0 {
		return nil, errors.New("convert-qcow2-to-vhdx requires --input and --output")
	}
	if _, err := inspectQCOW2([]string{*input}); err != nil {
		return nil, err
	}
	result, err := cloudosruntime.ConvertQCOW2ToVHDX(context.Background(), *input, *output)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func createChild(args []string) (any, error) {
	fs := flag.NewFlagSet("create-child", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "child VHDX path")
	force := fs.Bool("force", false, "replace an existing child atomically")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *parent == "" || *child == "" || fs.NArg() != 0 {
		return nil, errors.New("create-child requires --parent and --child")
	}
	info, err := vhdx.CreateDifferencing(*parent, *child, vhdx.DiffOptions{Overwrite: *force})
	if err != nil {
		return nil, err
	}
	return info, nil
}

func verifyChild(args []string) (any, error) {
	parent, child, err := childPaths("verify-child", args)
	if err != nil {
		return nil, err
	}
	if err := vhdx.VerifyChild(parent, child); err != nil {
		return nil, err
	}
	return map[string]any{"parent": parent, "child": child}, nil
}

func restoreChild(args []string) (any, error) {
	fs := flag.NewFlagSet("restore-child", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "current child VHDX path")
	empty := fs.String("empty-child", "", "verified empty child VHDX path")
	recovery := fs.String("recovery-dir", "", "directory for the previous child")
	bootState := fs.String("boot-state", "", "boot-state.json path")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *parent == "" || *child == "" || *empty == "" || *recovery == "" || *bootState == "" || fs.NArg() != 0 {
		return nil, errors.New("restore-child requires --parent, --child, --empty-child, --recovery-dir, and --boot-state")
	}
	if err := cloudosruntime.RestoreVHDXChild(context.Background(), cloudosruntime.RestoreChildRequest{
		BasePath:       *parent,
		ChildPath:      *child,
		ChildEmptyPath: *empty,
		RecoveryDir:    *recovery,
		BootStatePath:  *bootState,
	}); err != nil {
		return nil, err
	}
	return map[string]any{"parent": *parent, "child": *child, "restored": true}, nil
}

func childPaths(command string, args []string) (string, string, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "child VHDX path")
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if *parent == "" || *child == "" || fs.NArg() != 0 {
		return "", "", fmt.Errorf("%s requires --parent and --child", command)
	}
	return *parent, *child, nil
}

// Command cloudos-runtime exposes the local CloudOS image and child-disk API.
// It accepts structured arguments only and never invokes a shell.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/lancontrol"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

const installedGUIPath = "/opt/tci/cloudos/admin-client"

func main() {
	if len(os.Args) == 4 && os.Args[1] == "internal-prepare-boot" {
		if err := awaitReadyBoot(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "internal-prepare-restore" {
		if err := awaitReadyBoot(os.Args[2], "restore"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-prewarm" {
		if err := runPrewarmDaemon(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-warm-default" {
		if err := prewarmDefaultInstance(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-fast-reboot" {
		if err := runFastReboot(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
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
	return dispatch(args, os.Stdin, stdout, stderr, installed)
}

func dispatch(args []string, stdin io.Reader, stdout, stderr io.Writer, installed desktopOperation) int {
	if len(args) == 0 {
		return emitError(stdout, "usage", "a command is required", 2)
	}
	command := args[0]
	var result any
	var err error
	switch command {
	case "maintenance":
		if len(args) != 2 {
			return emitError(stdout, command, "需要一个维护操作名", 2)
		}
		result, err = maintenanceRequest(args[1], stdin)
	case "desktop-lan":
		if len(args) != 2 {
			return emitError(stdout, command, "同传命令需要一个操作名", 2)
		}
		var req lancontrol.Request
		req, err = lancontrol.Parse(args[1], stdin)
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
	return emitResponse(stdout, command, result, err)
}

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	espPartitionType  = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	windowsBootLoader = `\EFI\Microsoft\Boot\bootmgfw.efi`
	windowsBootLabel  = "TCI Windows"
)

var newDiskRunner = func() commandRunner { return NewCommandRunner() }
var efiFirmwareSysPath = "/sys/firmware/efi"

var efiEntryPattern = regexp.MustCompile(`^Boot([0-9A-Fa-f]{4})\*?\s+(.+?)(\s+\S+\(.*)?$`)

type UEFIBootEntry struct {
	BootNum      string `json:"boot_num"`
	Label        string `json:"label"`
	ESPPartition string `json:"esp_partition"`
	PartitionNum string `json:"partition_number"`
	Loader       string `json:"loader"`
	BootNext     bool   `json:"boot_next"`
}

type lsblkNode struct {
	Name       string      `json:"name"`
	Path       string      `json:"path"`
	Type       string      `json:"type"`
	PartType   string      `json:"parttype"`
	MountPoint string      `json:"mountpoint"`
	Children   []lsblkNode `json:"children"`
}

func validateTargetDisk(ctx context.Context, runner commandRunner, target string, minimumSize uint64, operation string) error {
	typeResult, err := runner.Run(ctx, ToolLsblk, "-dnpo", "TYPE", target)
	if err != nil || strings.TrimSpace(typeResult.Stdout) != "disk" {
		return &Error{Code: "target-disk-not-whole-disk", Operation: operation, Path: target, Err: fmt.Errorf("lsblk type=%q", strings.TrimSpace(typeResult.Stdout))}
	}
	identity, err := runner.Run(ctx, ToolLsblk, "-dnro", "RM,TRAN", target)
	fields := strings.Fields(identity.Stdout)
	if err != nil || len(fields) < 1 || len(fields) > 2 || (fields[0] != "0" && fields[0] != "1") {
		return &Error{Code: "target-disk-state-unavailable", Operation: operation, Path: target, Err: errors.New("cannot identify target transport")}
	}
	if fields[0] == "1" || (len(fields) == 2 && strings.EqualFold(fields[1], "usb")) {
		return &Error{Code: "target-is-external-media", Operation: operation, Path: target, Err: errors.New("外接导入介质不能用作物化或还原的目标盘")}
	}
	sizeResult, err := runner.Run(ctx, ToolLsblk, "-bdno", "SIZE", target)
	if err != nil {
		return &Error{Code: "target-disk-size-unavailable", Operation: operation, Path: target, Err: err}
	}
	var targetSize uint64
	if _, err := fmt.Sscanf(strings.TrimSpace(sizeResult.Stdout), "%d", &targetSize); err != nil || targetSize < minimumSize {
		return &Error{Code: "disk-too-small", Operation: operation, Path: target, Err: fmt.Errorf("target size %d, image size %d", targetSize, minimumSize)}
	}
	mounts, err := runner.Run(ctx, ToolLsblk, "-nrpo", "MOUNTPOINT", target)
	if err != nil {
		return &Error{Code: "target-disk-state-unavailable", Operation: operation, Path: target, Err: err}
	}
	for _, line := range strings.Split(mounts.Stdout, "\n") {
		if strings.TrimSpace(line) != "" {
			return &Error{Code: "target-disk-in-use", Operation: operation, Path: target, Err: fmt.Errorf("target disk has mounted filesystem %s; the CloudOS boot medium cannot be overwritten", strings.TrimSpace(line))}
		}
	}
	return nil
}

func writeImageToDisk(ctx context.Context, runner commandRunner, imagePath, target, operation string) error {
	if _, err := runner.Run(ctx, ToolQemuImg, "convert", "-p", "-O", "raw", imagePath, target); err != nil {
		return &Error{Code: "materialization-write-failed", Operation: operation, Path: target, Err: err}
	}
	if _, err := runner.Run(ctx, ToolSync); err != nil {
		return &Error{Code: "disk-sync-failed", Operation: operation, Path: target, Err: err}
	}
	if _, err := runner.Run(ctx, ToolPartprobe, target); err != nil {
		return &Error{Code: "partition-reread-failed", Operation: operation, Path: target, Err: err}
	}
	if _, err := runner.Run(ctx, ToolUdevadm, "settle", "--timeout=15"); err != nil {
		return &Error{Code: "partition-settle-failed", Operation: operation, Path: target, Err: err}
	}
	return nil
}

func requireUEFIFirmware() error {
	if _, err := os.Stat(efiFirmwareSysPath); err != nil {
		return &Error{Code: "uefi-unavailable", Operation: "check boot firmware", Err: fmt.Errorf("start CloudOS in UEFI mode before deploying Windows: %w", err)}
	}
	return nil
}

// ConfigureWindowsUEFIBoot registers the materialized disk's Windows Boot
// Manager in firmware and sets BootNext so the next reboot starts Windows on
// bare metal.
func ConfigureWindowsUEFIBoot(ctx context.Context, runner commandRunner, target string) (UEFIBootEntry, error) {
	entry := UEFIBootEntry{Label: windowsBootLabel, Loader: windowsBootLoader}
	if err := requireUEFIFirmware(); err != nil {
		return entry, err
	}
	esp, err := findESP(ctx, runner, target)
	if err != nil {
		return entry, err
	}
	entry.ESPPartition = esp.Path
	partition, err := os.ReadFile(filepath.Join("/sys/class/block", esp.Name, "partition"))
	if err != nil {
		return entry, &Error{Code: "esp-partition-number-unavailable", Operation: "configure uefi boot", Path: esp.Path, Err: err}
	}
	entry.PartitionNum = strings.TrimSpace(string(partition))
	if err := verifyWindowsLoader(ctx, runner, esp.Path); err != nil {
		return entry, err
	}
	if err := removeBootEntries(ctx, runner, windowsBootLabel); err != nil {
		return entry, err
	}
	if _, err := runner.Run(ctx, ToolEfibootmgr, "--create", "--disk", target, "--part", entry.PartitionNum, "--label", windowsBootLabel, "--loader", windowsBootLoader); err != nil {
		return entry, &Error{Code: "uefi-entry-create-failed", Operation: "configure uefi boot", Path: target, Err: err}
	}
	listing, err := runner.Run(ctx, ToolEfibootmgr)
	if err != nil {
		return entry, &Error{Code: "uefi-entry-list-failed", Operation: "configure uefi boot", Err: err}
	}
	numbers := bootEntriesWithLabel(listing.Stdout, windowsBootLabel)
	if len(numbers) == 0 {
		return entry, &Error{Code: "uefi-entry-missing", Operation: "configure uefi boot", Err: errors.New("created boot entry was not found")}
	}
	entry.BootNum = numbers[len(numbers)-1]
	if _, err := runner.Run(ctx, ToolEfibootmgr, "--bootnext", entry.BootNum); err != nil {
		return entry, &Error{Code: "uefi-bootnext-failed", Operation: "configure uefi boot", Err: err}
	}
	entry.BootNext = true
	return entry, nil
}

func findESP(ctx context.Context, runner commandRunner, target string) (lsblkNode, error) {
	for attempt := 0; ; attempt++ {
		part, err := readESP(ctx, runner, target)
		var reported *Error
		if !errors.As(err, &reported) || reported.Code != "esp-not-found" || attempt >= 10 {
			return part, err
		}
		select {
		case <-ctx.Done():
			return lsblkNode{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func readESP(ctx context.Context, runner commandRunner, target string) (lsblkNode, error) {
	result, err := runner.Run(ctx, ToolLsblk, "-J", "-p", "-o", "NAME,PATH,TYPE,PARTTYPE,MOUNTPOINT", target)
	if err != nil {
		return lsblkNode{}, &Error{Code: "esp-discovery-failed", Operation: "configure uefi boot", Path: target, Err: err}
	}
	var response struct {
		BlockDevices []lsblkNode `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &response); err != nil {
		return lsblkNode{}, &Error{Code: "esp-discovery-failed", Operation: "configure uefi boot", Path: target, Err: err}
	}
	for _, disk := range response.BlockDevices {
		for _, part := range disk.Children {
			if strings.EqualFold(part.PartType, espPartitionType) {
				if part.Path == "" {
					part.Path = part.Name
				}
				part.Name = filepath.Base(part.Path)
				return part, nil
			}
		}
	}
	return lsblkNode{}, &Error{Code: "esp-not-found", Operation: "configure uefi boot", Path: target, Err: errors.New("no GPT EFI system partition visible on target disk; check partition discovery and repair boot before rewriting the disk")}
}

func verifyWindowsLoader(ctx context.Context, runner commandRunner, espPath string) error {
	mountDir, err := os.MkdirTemp("", "tci-esp-")
	if err != nil {
		return &Error{Code: "esp-mount-failed", Operation: "verify windows loader", Path: espPath, Err: err}
	}
	defer os.Remove(mountDir)
	if _, err := runner.Run(ctx, ToolMount, "-o", "ro", "-t", "vfat", espPath, mountDir); err != nil {
		return &Error{Code: "esp-mount-failed", Operation: "verify windows loader", Path: espPath, Err: err}
	}
	defer runner.Run(context.Background(), ToolUmount, mountDir)
	loader := filepath.Join(mountDir, "EFI", "Microsoft", "Boot", "bootmgfw.efi")
	if _, err := os.Stat(loader); err != nil {
		return &Error{Code: "windows-loader-missing", Operation: "verify windows loader", Path: espPath, Err: errors.New("EFI/Microsoft/Boot/bootmgfw.efi not found on ESP")}
	}
	return nil
}

func removeBootEntries(ctx context.Context, runner commandRunner, label string) error {
	listing, err := runner.Run(ctx, ToolEfibootmgr)
	if err != nil {
		return &Error{Code: "uefi-entry-list-failed", Operation: "configure uefi boot", Err: err}
	}
	for _, number := range bootEntriesWithLabel(listing.Stdout, label) {
		if _, err := runner.Run(ctx, ToolEfibootmgr, "--bootnum", number, "--delete-bootnum"); err != nil {
			return &Error{Code: "uefi-entry-delete-failed", Operation: "configure uefi boot", Err: err}
		}
	}
	return nil
}

func bootEntriesWithLabel(listing, label string) []string {
	numbers := make([]string, 0)
	for _, line := range strings.Split(listing, "\n") {
		match := efiEntryPattern.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		if strings.TrimSpace(match[2]) == label {
			numbers = append(numbers, strings.ToUpper(match[1]))
		}
	}
	return numbers
}

func Power(ctx context.Context, action string) (map[string]any, error) {
	verbs := map[string]string{"reboot": "reboot", "shutdown": "poweroff"}
	messages := map[string]string{"reboot": "正在重启", "shutdown": "正在关机"}
	verb := verbs[action]
	if verb == "" {
		return nil, &Error{Code: "invalid-request", Operation: "power", Err: fmt.Errorf("unsupported power action %q", action)}
	}
	if _, err := newDiskRunner().Run(ctx, ToolSystemctl, verb); err != nil {
		return nil, &Error{Code: "power-action-failed", Operation: action, Err: err}
	}
	return map[string]any{"action": action, "message": messages[action]}, nil
}

func ListSnapshots(snapshotDir string) ([]SnapshotInfo, error) {
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return nil, err
	}
	result := make([]SnapshotInfo, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(snapshotDir, entry.Name(), "system.json"))
		if err != nil {
			continue
		}
		var info SnapshotInfo
		if json.Unmarshal(data, &info) == nil && info.SnapshotID != "" {
			result = append(result, info)
		}
	}
	return result, nil
}

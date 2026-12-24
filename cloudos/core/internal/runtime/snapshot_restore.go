package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type RestoreSnapshotRequest struct {
	SnapshotID        string
	SnapshotDir       string
	TargetDisk        string
	ConfirmTargetDisk string
	StatePath         string
	DryRun            bool
	AllowDestructive  bool
}

type RestoreSnapshotResult struct {
	OperationID  string         `json:"operation_id"`
	SnapshotID   string         `json:"snapshot_id"`
	TargetDisk   string         `json:"target_disk"`
	Status       string         `json:"status"`
	Stage        string         `json:"stage"`
	Progress     int            `json:"progress"`
	Message      string         `json:"message"`
	RecoveryPath string         `json:"recovery_path,omitempty"`
	BootEntry    *UEFIBootEntry `json:"boot_entry,omitempty"`
}

type RestoreState struct {
	OperationID string `json:"operation_id"`
	SnapshotID  string `json:"snapshot_id"`
	TargetDisk  string `json:"target_disk"`
	Status      string `json:"status"`
	UpdatedAt   string `json:"updated_at"`
}

func RestoreQCOW2Snapshot(ctx context.Context, request RestoreSnapshotRequest) (RestoreSnapshotResult, error) {
	if request.SnapshotID == "" || request.SnapshotDir == "" || request.TargetDisk == "" {
		return RestoreSnapshotResult{}, &Error{Code: "invalid-request", Operation: "restore snapshot", Err: errors.New("snapshot ID, snapshot directory, and target disk are required")}
	}
	if request.ConfirmTargetDisk != request.TargetDisk {
		return RestoreSnapshotResult{}, &Error{Code: "target-confirmation-mismatch", Operation: "restore snapshot", Path: request.TargetDisk, Err: errors.New("target disk confirmation does not match")}
	}
	if strings.ContainsAny(request.SnapshotID, `/\\`) || strings.HasPrefix(request.SnapshotID, ".") {
		return RestoreSnapshotResult{}, &Error{Code: "invalid-request", Operation: "restore snapshot", Err: errors.New("invalid snapshot ID")}
	}
	if request.StatePath == "" {
		request.StatePath = filepath.Join(request.SnapshotDir, "restore-state.json")
	}
	if !request.DryRun && !request.AllowDestructive {
		return RestoreSnapshotResult{}, &Error{Code: "destructive-confirmation-required", Operation: "restore snapshot", Path: request.TargetDisk, Err: errors.New("allow destructive must be true")}
	}
	if err := ValidateSnapshotChain(ctx, request.SnapshotDir, request.SnapshotID); err != nil {
		return RestoreSnapshotResult{}, err
	}
	metadata, err := readSnapshotInfo(request.SnapshotDir, request.SnapshotID)
	if err != nil {
		return RestoreSnapshotResult{}, err
	}
	runner := newDiskRunner()
	if !request.DryRun {
		if err := validateTargetDisk(ctx, runner, request.TargetDisk, metadata.VirtualSize, "restore snapshot"); err != nil {
			return RestoreSnapshotResult{}, err
		}
	}
	operationID := "restore-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	result := RestoreSnapshotResult{
		OperationID: operationID, SnapshotID: request.SnapshotID, TargetDisk: request.TargetDisk,
		Status: "dry-run", Stage: "validated", Progress: 100,
		Message: "快照链校验通过；已生成恢复预览，未写入目标磁盘",
	}
	if !request.DryRun {
		if err := persistRestoreState(request.StatePath, RestoreState{OperationID: operationID, SnapshotID: request.SnapshotID, TargetDisk: request.TargetDisk, Status: "writing", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
			return RestoreSnapshotResult{}, err
		}
		if err := writeImageToDisk(ctx, runner, metadata.ImagePath, request.TargetDisk, "restore snapshot"); err != nil {
			_ = persistRestoreState(request.StatePath, RestoreState{OperationID: operationID, SnapshotID: request.SnapshotID, TargetDisk: request.TargetDisk, Status: "failed", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
			return RestoreSnapshotResult{}, err
		}
		entry, err := ConfigureWindowsUEFIBoot(ctx, runner, request.TargetDisk)
		if err != nil {
			_ = persistRestoreState(request.StatePath, RestoreState{OperationID: operationID, SnapshotID: request.SnapshotID, TargetDisk: request.TargetDisk, Status: "boot-config-failed", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
			return RestoreSnapshotResult{}, err
		}
		result.BootEntry = &entry
		result.Status, result.Stage = "success", "completed"
		result.Message = "快照已写入目标磁盘，重启后将直接启动 Windows"
	}
	state := RestoreState{OperationID: operationID, SnapshotID: request.SnapshotID, TargetDisk: request.TargetDisk, Status: result.Status, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := persistRestoreState(request.StatePath, state); err != nil {
		return RestoreSnapshotResult{}, err
	}
	return result, nil
}

func readSnapshotInfo(snapshotDir, snapshotID string) (SnapshotInfo, error) {
	data, err := os.ReadFile(filepath.Join(snapshotDir, snapshotID, "system.json"))
	if err != nil {
		return SnapshotInfo{}, &Error{Code: "snapshot-parent-missing", Operation: "restore snapshot", Path: snapshotID, Err: err}
	}
	var info SnapshotInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return SnapshotInfo{}, &Error{Code: "image-chain-invalid", Operation: "restore snapshot", Path: snapshotID, Err: err}
	}
	return info, nil
}

func persistRestoreState(statePath string, state RestoreState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(statePath, append(data, '\n'))
}

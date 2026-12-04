package agent

import (
	"encoding/json"
	"fmt"
)

type RegisterRequest struct {
	Name      string `json:"name"`
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Hostname  string `json:"hostname"`
	BootMode  string `json:"boot_mode"`
	AgentMode string `json:"agent_mode"`
	CPU       string `json:"cpu"`
	Memory    int64  `json:"memory"`
	DiskSize  int64  `json:"disk_size"`
}

type RegisterResponse struct {
	TerminalID int64  `json:"terminal_id"`
	Token      string `json:"terminal_token"`
}

type HeartbeatRequest struct {
	Status        string `json:"status"`
	IP            string `json:"ip"`
	CurrentSystem string `json:"current_system"`
}

type Task struct {
	ID          int64  `json:"id"`
	TargetID    int64  `json:"target_id"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	Progress    int    `json:"progress"`
	Stage       string `json:"stage"`
	PayloadJSON string `json:"payload_json"`
}

type StageProgress struct {
	Stage    string
	Progress int
	Status   string
}

type TaskProgressRequest struct {
	Status       string `json:"status"`
	Progress     int    `json:"progress"`
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

type TargetDiskIdentity struct {
	Path   string `json:"path"`
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Size   int64  `json:"size"`
}

func (identity *TargetDiskIdentity) UnmarshalJSON(data []byte) error {
	var path string
	if err := json.Unmarshal(data, &path); err == nil {
		identity.Path = path
		return nil
	}
	type targetDiskIdentity TargetDiskIdentity
	var decoded targetDiskIdentity
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*identity = TargetDiskIdentity(decoded)
	return nil
}

type DiskTaskPayload struct {
	SnapshotID          string             `json:"snapshot_id"`
	ParentSnapshotID    string             `json:"parent_snapshot_id"`
	ImagePath           string             `json:"image_path"`
	BaseVHDX            string             `json:"base_vhdx"`
	ChildVHDX           string             `json:"child_vhdx"`
	ChildEmptyVHDX      string             `json:"child_empty_vhdx"`
	TargetDisk          TargetDiskIdentity `json:"target_disk"`
	MaterializationMode string             `json:"materialization_mode"`
}

type CloudOSEntryRequest struct {
	TaskID         int64           `json:"task_id"`
	TaskType       string          `json:"task_type"`
	DiskTask       DiskTaskPayload `json:"disk_task"`
	RebootRequired bool            `json:"reboot_required"`
}

func DecodeDiskTaskPayload(task Task) (DiskTaskPayload, error) {
	if task.PayloadJSON == "" {
		return DiskTaskPayload{}, fmt.Errorf("task %d has empty disk payload", task.ID)
	}
	var payload DiskTaskPayload
	if err := json.Unmarshal([]byte(task.PayloadJSON), &payload); err != nil {
		return DiskTaskPayload{}, fmt.Errorf("decode %s payload: %w", task.Type, err)
	}
	if payload.TargetDisk.Path == "" {
		return DiskTaskPayload{}, fmt.Errorf("decode %s payload: target_disk.path is required", task.Type)
	}
	if (task.Type == "create_snapshot" || task.Type == "restore_snapshot") && payload.SnapshotID == "" {
		return DiskTaskPayload{}, fmt.Errorf("decode %s payload: snapshot_id is required", task.Type)
	}
	if payload.MaterializationMode == "" {
		payload.MaterializationMode = "disk"
	}
	return payload, nil
}

func FailureProgress(taskType, errorCode, errorMessage string) TaskProgressRequest {
	return TaskProgressRequest{
		Status:       "failed",
		Progress:     100,
		Stage:        "recoverable-failed",
		Message:      fmt.Sprintf("%s failed: %s", taskType, errorMessage),
		ErrorCode:    errorCode,
		ErrorMessage: errorMessage,
	}
}

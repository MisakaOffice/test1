package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type SnapshotRequest struct {
	SourceDisk       string
	SnapshotID       string
	ParentSnapshotID string
	SnapshotDir      string
	DryRun           bool
}

type SnapshotInfo struct {
	SnapshotID       string `json:"snapshot_id"`
	ParentSnapshotID string `json:"parent_snapshot_id,omitempty"`
	ImagePath        string `json:"image_path"`
	VirtualSize      uint64 `json:"virtual_size"`
	ActualSize       int64  `json:"actual_size"`
	SHA256           string `json:"sha256"`
	CaptureMode      string `json:"capture_mode"`
	CreatedAt        string `json:"created_at"`
}

func CreateQCOW2Snapshot(ctx context.Context, request SnapshotRequest) (SnapshotInfo, error) {
	if request.SourceDisk == "" || request.SnapshotID == "" || request.SnapshotDir == "" {
		return SnapshotInfo{}, &Error{Code: "invalid-request", Operation: "create snapshot", Err: errors.New("source disk, snapshot ID, and snapshot directory are required")}
	}
	if strings.ContainsAny(request.SnapshotID, `/\\`) || strings.HasPrefix(request.SnapshotID, ".") {
		return SnapshotInfo{}, &Error{Code: "invalid-request", Operation: "create snapshot", Err: errors.New("invalid snapshot ID")}
	}
	runner := NewCommandRunner()
	typeResult, err := runner.Run(ctx, ToolLsblk, "-dnro", "TYPE", request.SourceDisk)
	if err != nil || strings.TrimSpace(typeResult.Stdout) != "disk" {
		return SnapshotInfo{}, &Error{Code: "source-disk-not-whole-disk", Operation: "create snapshot", Path: request.SourceDisk, Err: err}
	}
	root := filepath.Join(request.SnapshotDir, request.SnapshotID)
	imagePath := filepath.Join(root, "snapshot.qcow2")
	metadataPath := filepath.Join(root, "system.json")
	if _, err := os.Stat(root); err == nil {
		return SnapshotInfo{}, &Error{Code: "snapshot-exists", Operation: "create snapshot", Path: root, Err: errors.New("snapshot already exists")}
	}
	result := SnapshotInfo{SnapshotID: request.SnapshotID, ParentSnapshotID: request.ParentSnapshotID, ImagePath: imagePath, CaptureMode: "full_capture", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if request.DryRun {
		return result, nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return SnapshotInfo{}, err
	}
	tmp := imagePath + ".tmp"
	defer os.Remove(tmp)
	if _, err := runner.Run(ctx, ToolQemuImg, "convert", "-p", "-O", "qcow2", "-f", "raw", request.SourceDisk, tmp); err != nil {
		return SnapshotInfo{}, &Error{Code: "snapshot-capture-failed", Operation: "create snapshot", Path: request.SourceDisk, Err: err}
	}
	if _, err := runner.Run(ctx, ToolQemuImg, "check", tmp); err != nil {
		return SnapshotInfo{}, &Error{Code: "snapshot-invalid", Operation: "check snapshot", Path: tmp, Err: err}
	}
	digest, err := sha256File(tmp)
	if err != nil {
		return SnapshotInfo{}, err
	}
	stat, err := os.Stat(tmp)
	if err != nil {
		return SnapshotInfo{}, err
	}
	info, err := InspectQCOW2(ctx, tmp)
	if err != nil {
		return SnapshotInfo{}, err
	}
	result.SHA256 = digest
	result.ActualSize = stat.Size()
	result.VirtualSize = info.VirtualSize
	if err := os.Rename(tmp, imagePath); err != nil {
		return SnapshotInfo{}, err
	}
	data, _ := json.MarshalIndent(result, "", "  ")
	if err := writeFileAtomic(metadataPath, append(data, '\n')); err != nil {
		return SnapshotInfo{}, err
	}
	return result, nil
}

func ValidateSnapshotChain(ctx context.Context, snapshotDir, snapshotID string) error {
	if snapshotDir == "" || snapshotID == "" {
		return &Error{Code: "invalid-request", Operation: "validate snapshot chain", Err: errors.New("snapshot directory and ID are required")}
	}
	visited := map[string]bool{}
	for current := snapshotID; current != ""; {
		if visited[current] {
			return &Error{Code: "image-chain-invalid", Operation: "validate snapshot chain", Err: fmt.Errorf("cycle at %s", current)}
		}
		visited[current] = true
		metadataPath := filepath.Join(snapshotDir, current, "system.json")
		data, err := os.ReadFile(metadataPath)
		if err != nil {
			return &Error{Code: "snapshot-parent-missing", Operation: "validate snapshot chain", Path: current, Err: err}
		}
		var info SnapshotInfo
		if err := json.Unmarshal(data, &info); err != nil || info.SnapshotID != current {
			return &Error{Code: "image-chain-invalid", Operation: "validate snapshot chain", Path: current, Err: errors.New("invalid metadata")}
		}
		digest, err := sha256File(info.ImagePath)
		if err != nil || !strings.EqualFold(digest, info.SHA256) {
			return &Error{Code: "image-chain-invalid", Operation: "validate snapshot chain", Path: current, Err: errors.New("checksum mismatch")}
		}
		if _, err := InspectQCOW2(ctx, info.ImagePath); err != nil {
			return err
		}
		current = info.ParentSnapshotID
	}
	return nil
}

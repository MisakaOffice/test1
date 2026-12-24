package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/desktop"
	"clouddesktop/cloudos/core/internal/desktopvolume"
	"clouddesktop/cloudos/core/internal/nativevhd"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

type desktopOperation func(context.Context, string, desktop.Request, desktop.Progress) (desktop.Reply, error)

func handleDesktop(ctx context.Context, command string, args []string, stderr io.Writer, installed desktopOperation) (any, error) {
	req := desktop.Request{Action: command}
	system := ""
	seen := map[string]bool{}
	if len(args)%2 != 0 {
		return nil, errNativeArguments
	}
	for index := 0; index < len(args); index += 2 {
		key, value := args[index], args[index+1]
		if seen[key] || value == "" {
			return nil, errNativeArguments
		}
		seen[key] = true
		switch key {
		case "--system-id":
			system = value
		case "--mode":
			req.Mode = value
		case "--name":
			req.Name = value
		case "--snapshot":
			req.Snapshot = value
		case "--operation":
			req.Operation = value
		default:
			return nil, errNativeArguments
		}
	}
	if !validNativeID(system) || !strings.HasPrefix(command, "desktop-") || !req.Valid() {
		return nil, errNativeArguments
	}
	var progress desktop.Progress
	switch command {
	case "desktop-create":
		progress = snapshotProgressWriter(stderr, time.Now)
	case "desktop-start", "desktop-rollback":
		progress = restoreProgressWriter(stderr, time.Now, command == "desktop-start")
	}
	reply, err := installed(ctx, system, req, progress)
	if reply.ImageUpdates != nil && (command != "desktop-status" || os.Getenv("CLOUDOS_FLEET_INVENTORY") != "1") {
		updates := *reply.ImageUpdates
		updates.LineageID, updates.V0SHA256, updates.ContentSHA256 = "", "", ""
		reply.ImageUpdates = &updates
	}
	if err != nil && command == "desktop-status" {
		return desktop.NotReady(system, err), nil
	}
	if command == "desktop-create" && (errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) ||
		errors.Is(err, desktopvolume.ErrRepositorySpace) || errors.Is(err, nativevhd.ErrCapacity)) {
		err = &cloudosruntime.Error{Code: "insufficient-space", Operation: "快照仓库空间或磁盘配额不足", Err: err}
	}
	return reply, err
}

const (
	maxSnapshotProgressBytes = 1<<53 - 1
	snapshotProgressSteps    = 1024
	snapshotProgressInterval = 250 * time.Millisecond
)

type snapshotProgressEvent struct {
	Event string `json:"event"`
	Phase string `json:"phase"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

func snapshotPhaseOrder(phase string) int {
	switch phase {
	case "capture":
		return 1
	case "verify":
		return 2
	case "finalize":
		return 3
	default:
		return 0
	}
}

func snapshotProgressWriter(stderr io.Writer, now func() time.Time) desktop.Progress {
	return desktopProgressWriter(stderr, now, "snapshot-progress", snapshotPhaseOrder)
}

func restoreProgressWriter(stderr io.Writer, now func() time.Time, boot bool) desktop.Progress {
	return desktopProgressWriter(stderr, now, "restore-progress", func(phase string) int {
		switch phase {
		case "checksum":
			return 1
		case "validate":
			return 2
		case "apply":
			return 3
		case "flush":
			return 4
		case "readback":
			return 5
		case "boot":
			if boot {
				return 6
			}
		}
		return 0
	})
}

func desktopProgressWriter(stderr io.Writer, now func() time.Time, event string, phaseOrder func(string) int) desktop.Progress {
	if stderr == nil {
		return nil
	}
	encoder := json.NewEncoder(stderr)
	var last snapshotProgressEvent
	var lastTime time.Time
	return func(phase string, done, total int64) {
		order := phaseOrder(phase)
		if encoder == nil || order == 0 || order < phaseOrder(last.Phase) || total <= 0 || total > maxSnapshotProgressBytes || done < 0 || done > total {
			return
		}
		if (phase == "flush" || phase == "boot") && (total != 1 || phase != last.Phase && done != 0) {
			return
		}
		current := now()
		if phase == last.Phase {
			if total != last.Total || done <= last.Done {
				return
			}
			step := (total + snapshotProgressSteps - 1) / snapshotProgressSteps
			if done < total && (done-last.Done < step || current.Sub(lastTime) < snapshotProgressInterval) {
				return
			}
		}
		next := snapshotProgressEvent{Event: event, Phase: phase, Done: done, Total: total}
		if err := encoder.Encode(next); err != nil {
			encoder = nil
			return
		}
		last, lastTime = next, current
	}
}

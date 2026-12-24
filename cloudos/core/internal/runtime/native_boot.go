package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"clouddesktop/cloudos/core/internal/vhdx"
)

type commandRunner interface {
	Run(context.Context, Tool, ...string) (CommandResult, error)
}

type NativeBootRequest struct {
	BasePath       string
	ChildPath      string
	ChildEmptyPath string
	WindowsDir     string
	EFIPartition   string
	DiskpartScript string
	Runner         commandRunner
	DryRun         bool
}

type NativeBootResult struct {
	DryRun         bool
	BasePath       string
	ChildPath      string
	ChildEmptyPath string
	BaseDataGUID   string
}

type RestoreChildRequest struct {
	BasePath       string
	ChildPath      string
	ChildEmptyPath string
	RecoveryDir    string
	BootStatePath  string
}

func PrepareNativeBoot(ctx context.Context, request NativeBootRequest) (NativeBootResult, error) {
	result := NativeBootResult{DryRun: request.DryRun, BasePath: request.BasePath, ChildPath: request.ChildPath, ChildEmptyPath: request.ChildEmptyPath}
	base, err := inspectBase(request.BasePath)
	if err != nil {
		return result, err
	}
	result.BaseDataGUID = base.DataWriteGUID.String()
	if request.DryRun {
		return result, nil
	}
	if request.ChildPath == "" || request.ChildEmptyPath == "" {
		return result, runtimeError(ErrCodeValidation, "child and child-empty paths are required", nil)
	}
	if request.Runner == nil {
		request.Runner = NewCommandRunner()
	}

	scriptPath := request.DiskpartScript
	removeScript := false
	if scriptPath == "" {
		file, createErr := os.CreateTemp(filepath.Dir(request.ChildPath), "native-boot-*.diskpart")
		if createErr != nil {
			return result, runtimeError(ErrCodeNativeBootRequired, "cannot create diskpart script", createErr)
		}
		scriptPath = file.Name()
		removeScript = true
		defer os.Remove(scriptPath)
		contents := fmt.Sprintf("select vdisk file=\"%s\"\ncreate vdisk file=\"%s\" parent=\"%s\"\n", request.ChildPath, request.ChildPath, request.BasePath)
		if _, err := file.WriteString(contents); err != nil {
			file.Close()
			return result, runtimeError(ErrCodeNativeBootRequired, "cannot write diskpart script", err)
		}
		if err := file.Close(); err != nil {
			return result, runtimeError(ErrCodeNativeBootRequired, "cannot close diskpart script", err)
		}
	}
	_, err = request.Runner.Run(ctx, ToolDiskpart, "/s", scriptPath)
	if err != nil {
		if removeScript && errors.Is(err, os.ErrNotExist) {
			return result, runtimeError(ErrCodeNativeBootRequired, "Windows diskpart is unavailable", err)
		}
		return result, runtimeError(ErrCodeNativeBootRequired, "diskpart native boot initialization failed", err)
	}
	if request.WindowsDir != "" && request.EFIPartition != "" {
		if _, err := request.Runner.Run(ctx, ToolBcdboot, request.WindowsDir, "/s", request.EFIPartition, "/f", "UEFI"); err != nil {
			return result, runtimeError(ErrCodeNativeBootRequired, "bcdboot native boot initialization failed", err)
		}
	}
	if err := vhdx.VerifyChild(request.BasePath, request.ChildPath); err != nil {
		return result, runtimeError(ErrCodeValidation, "created child failed parent validation", err)
	}
	if err := copyFileAtomic(request.ChildPath, request.ChildEmptyPath); err != nil {
		return result, runtimeError(ErrCodeValidation, "cannot register empty child", err)
	}
	if err := vhdx.VerifyChild(request.BasePath, request.ChildEmptyPath); err != nil {
		return result, runtimeError(ErrCodeValidation, "empty child failed parent validation", err)
	}
	return result, nil
}

func RestoreVHDXChild(ctx context.Context, request RestoreChildRequest) error {
	if err := ctx.Err(); err != nil {
		return runtimeError(ErrCodeRestoreFailed, "restore canceled", err)
	}
	base, err := inspectBase(request.BasePath)
	if err != nil {
		return err
	}
	if request.ChildPath == "" || request.ChildEmptyPath == "" {
		return runtimeError(ErrCodeUninitialized, ErrUninitialized.Error(), ErrUninitialized)
	}
	if _, err := os.Stat(request.ChildPath); err != nil {
		return runtimeError(ErrCodeUninitialized, "current child is missing", fmt.Errorf("%w: %v", ErrUninitialized, err))
	}
	if err := vhdx.VerifyChild(request.BasePath, request.ChildPath); err != nil {
		return runtimeError(ErrCodeParentMismatch, "current child does not match base", errors.Join(ErrParentMismatch, err))
	}
	if err := vhdx.VerifyChild(request.BasePath, request.ChildEmptyPath); err != nil {
		return runtimeError(ErrCodeParentMismatch, "child-empty does not match base", errors.Join(ErrParentMismatch, err))
	}
	if request.RecoveryDir == "" || request.BootStatePath == "" {
		return runtimeError(ErrCodeUninitialized, "recovery and boot-state paths are required", ErrUninitialized)
	}
	if err := os.MkdirAll(request.RecoveryDir, 0o755); err != nil {
		return runtimeError(ErrCodeRestoreFailed, "cannot create recovery directory", err)
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	recoveryChild := filepath.Join(request.RecoveryDir, stamp+"-child.vhdx")
	if err := os.Rename(request.ChildPath, recoveryChild); err != nil {
		return runtimeError(ErrCodeRestoreFailed, "cannot move current child to recovery", err)
	}
	tmpChild := request.ChildPath + ".tmp"
	cleanup := func() {
		os.Remove(tmpChild)
		_ = os.Remove(request.ChildPath)
		_ = os.Rename(recoveryChild, request.ChildPath)
	}
	if err := runtimeCopyFile(tmpChild, request.ChildEmptyPath); err != nil {
		cleanup()
		return runtimeError(ErrCodeRestoreFailed, "cannot stage child-empty", err)
	}
	if err := vhdx.VerifyChild(request.BasePath, tmpChild); err != nil {
		cleanup()
		return runtimeError(ErrCodeRestoreFailed, "staged child failed parent validation", err)
	}
	if err := os.Rename(tmpChild, request.ChildPath); err != nil {
		cleanup()
		return runtimeError(ErrCodeRestoreFailed, "cannot atomically install child", err)
	}
	child, err := vhdx.Inspect(request.ChildPath)
	if err != nil {
		cleanup()
		return runtimeError(ErrCodeRestoreFailed, "installed child cannot be inspected", err)
	}
	state, err := marshalBootState(BootState{
		BasePath:       request.BasePath,
		ChildPath:      request.ChildPath,
		ChildEmptyPath: request.ChildEmptyPath,
		BaseDataGUID:   base.DataWriteGUID.String(),
		ChildDataGUID:  child.DataWriteGUID.String(),
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		cleanup()
		return runtimeError(ErrCodeRestoreFailed, "cannot encode boot state", err)
	}
	if err := writeFileAtomic(request.BootStatePath, state); err != nil {
		cleanup()
		return runtimeError(ErrCodeRestoreFailed, "cannot update boot state", err)
	}
	return nil
}

func inspectBase(path string) (*vhdx.Info, error) {
	if path == "" {
		return nil, runtimeError(ErrCodeUninitialized, ErrUninitialized.Error(), ErrUninitialized)
	}
	info, err := vhdx.Inspect(path)
	if err != nil {
		return nil, runtimeError(ErrCodeUninitialized, "base VHDX is not initialized", err)
	}
	if info.HasParent {
		return nil, runtimeError(ErrCodeValidation, "base VHDX must not have a parent", nil)
	}
	return info, nil
}

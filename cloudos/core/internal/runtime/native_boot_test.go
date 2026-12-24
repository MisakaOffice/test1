package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

type recordingRunner struct {
	result CommandResult
	err    error
	calls  []commandCall
}

type commandCall struct {
	tool Tool
	args []string
}

func (r *recordingRunner) Run(_ context.Context, tool Tool, args ...string) (CommandResult, error) {
	r.calls = append(r.calls, commandCall{tool: tool, args: append([]string(nil), args...)})
	return r.result, r.err
}

func TestPrepareNativeBootDryRunDoesNotInvokeWindowsTools(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.vhdx")
	createBase(t, base)
	runner := &recordingRunner{}

	result, err := PrepareNativeBoot(context.Background(), NativeBootRequest{
		BasePath:       base,
		ChildPath:      filepath.Join(dir, "child.vhdx"),
		ChildEmptyPath: filepath.Join(dir, "child-empty.vhdx"),
		DryRun:         true,
		Runner:         runner,
	})
	if err != nil {
		t.Fatalf("PrepareNativeBoot() error = %v", err)
	}
	if !result.DryRun {
		t.Fatal("expected dry-run result")
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry-run invoked Windows tools: %#v", runner.calls)
	}
}

func TestPrepareNativeBootReportsNativeBootRequiredWhenWindowsToolMissing(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.vhdx")
	createBase(t, base)
	runner := &recordingRunner{err: os.ErrNotExist}

	_, err := PrepareNativeBoot(context.Background(), NativeBootRequest{
		BasePath:       base,
		ChildPath:      filepath.Join(dir, "child.vhdx"),
		ChildEmptyPath: filepath.Join(dir, "child-empty.vhdx"),
		Runner:         runner,
	})
	assertRuntimeCode(t, err, ErrCodeNativeBootRequired)
}

func TestRestoreVHDXChildRejectsUninitializedState(t *testing.T) {
	dir := t.TempDir()
	err := RestoreVHDXChild(context.Background(), RestoreChildRequest{
		BasePath:       filepath.Join(dir, "base.vhdx"),
		ChildPath:      filepath.Join(dir, "child.vhdx"),
		ChildEmptyPath: filepath.Join(dir, "child-empty.vhdx"),
		RecoveryDir:    filepath.Join(dir, "recovery"),
		BootStatePath:  filepath.Join(dir, "boot-state.json"),
	})
	assertRuntimeCode(t, err, ErrCodeUninitialized)
}

func TestRestoreVHDXChildRejectsParentMismatchAndKeepsCurrentChild(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.vhdx")
	otherBase := filepath.Join(dir, "other-base.vhdx")
	child := filepath.Join(dir, "child.vhdx")
	empty := filepath.Join(dir, "child-empty.vhdx")
	createBase(t, base)
	createBase(t, otherBase)
	createChild(t, base, child)
	createChild(t, otherBase, empty)
	oldChild, err := os.ReadFile(child)
	if err != nil {
		t.Fatal(err)
	}

	err = RestoreVHDXChild(context.Background(), RestoreChildRequest{
		BasePath:       base,
		ChildPath:      child,
		ChildEmptyPath: empty,
		RecoveryDir:    filepath.Join(dir, "recovery"),
		BootStatePath:  filepath.Join(dir, "boot-state.json"),
	})
	if err == nil {
		t.Fatal("expected parent mismatch")
	}
	if !errors.Is(err, ErrParentMismatch) {
		t.Fatalf("error = %v, want ErrParentMismatch", err)
	}
	newChild, readErr := os.ReadFile(child)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(newChild) != string(oldChild) {
		t.Fatal("current child changed after parent mismatch")
	}
}

func TestRestoreVHDXChildFailurePreservesCurrentChild(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.vhdx")
	child := filepath.Join(dir, "child.vhdx")
	empty := filepath.Join(dir, "child-empty.vhdx")
	createBase(t, base)
	createChild(t, base, child)
	createChild(t, base, empty)
	oldChild, err := os.ReadFile(child)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, []byte("not a vhdx"), 0o644); err != nil {
		t.Fatal(err)
	}

	err = RestoreVHDXChild(context.Background(), RestoreChildRequest{
		BasePath:       base,
		ChildPath:      child,
		ChildEmptyPath: empty,
		RecoveryDir:    filepath.Join(dir, "recovery"),
		BootStatePath:  filepath.Join(dir, "boot-state.json"),
	})
	if err == nil {
		t.Fatal("expected restore failure")
	}
	newChild, readErr := os.ReadFile(child)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(newChild) != string(oldChild) {
		t.Fatal("current child was not preserved after restore failure")
	}
}

func TestRestoreVHDXChildBootStateFailureRestoresCurrentChild(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.vhdx")
	child := filepath.Join(dir, "child.vhdx")
	empty := filepath.Join(dir, "child-empty.vhdx")
	createBase(t, base)
	createChild(t, base, child)
	createChild(t, base, empty)
	oldChild, err := os.ReadFile(child)
	if err != nil {
		t.Fatal(err)
	}

	err = RestoreVHDXChild(context.Background(), RestoreChildRequest{
		BasePath:       base,
		ChildPath:      child,
		ChildEmptyPath: empty,
		RecoveryDir:    filepath.Join(dir, "recovery"),
		BootStatePath:  filepath.Join(dir, "missing", "boot-state.json"),
	})
	if err == nil {
		t.Fatal("expected boot-state write failure")
	}
	newChild, readErr := os.ReadFile(child)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(newChild) != string(oldChild) {
		t.Fatal("current child was not restored after boot-state failure")
	}
}

func createBase(t *testing.T, path string) {
	t.Helper()
	if err := vhdx.Create(path, vhdx.CreateOptions{VirtualDiskSize: 64 * vhdx.MiB}); err != nil {
		t.Fatal(err)
	}
}

func createChild(t *testing.T, parent, child string) {
	t.Helper()
	if _, err := vhdx.CreateDifferencing(parent, child, vhdx.DiffOptions{}); err != nil {
		t.Fatal(err)
	}
}

func assertRuntimeCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected runtime error code %q", want)
	}
	var typed *RuntimeError
	if !errors.As(err, &typed) {
		t.Fatalf("error %T = %v, want *RuntimeError", err, err)
	}
	if typed.Code != want {
		t.Fatalf("error code = %q, want %q", typed.Code, want)
	}
}

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateSnapshotChainRejectsInvalidHistory(t *testing.T) {
	restore := installImageCommandRunner(&imageFakeRunner{info: `{"format":"qcow2","virtual-size":8388608}`, check: `{"format":"qcow2"}`})
	defer restore()
	for _, test := range []struct{ name, parent, code string }{
		{"missing parent", "missing", "snapshot-parent-missing"},
		{"cycle", "child", "image-chain-invalid"},
		{"wrong checksum", "", "image-chain-invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			child := filepath.Join(dir, "child")
			if err := os.Mkdir(child, 0700); err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(child, "snapshot.qcow2")
			if err := os.WriteFile(image, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			digest, err := sha256File(image)
			if err != nil {
				t.Fatal(err)
			}
			if test.name == "wrong checksum" {
				digest = strings.Repeat("0", 64)
			}
			metadata, err := json.Marshal(SnapshotInfo{SnapshotID: "child", ParentSnapshotID: test.parent, ImagePath: image, SHA256: digest})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(child, "system.json"), metadata, 0600); err != nil {
				t.Fatal(err)
			}
			var failure *Error
			if err := ValidateSnapshotChain(context.Background(), dir, "child"); !errors.As(err, &failure) || failure.Code != test.code {
				t.Fatalf("got %v, want %s", err, test.code)
			}
		})
	}
}

func TestRestoreQCOW2SnapshotDryRunValidatesChainAndPersistsState(t *testing.T) {
	dir := t.TempDir()
	snapshotDir := filepath.Join(dir, "snapshots")
	snapshotRoot := filepath.Join(snapshotDir, "base")
	if err := os.MkdirAll(snapshotRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(snapshotRoot, "snapshot.qcow2")
	if err := os.WriteFile(imagePath, []byte("snapshot-image"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := sha256File(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	metadata := SnapshotInfo{
		SnapshotID:  "base",
		ImagePath:   imagePath,
		SHA256:      digest,
		CaptureMode: "full_capture",
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshotRoot, "system.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	restore := installImageCommandRunner(&imageFakeRunner{
		info:  `{"format":"qcow2","virtual-size":1048576}`,
		check: `{"format":"qcow2","corrupt":false,"leaks":false}`,
	})
	defer restore()

	statePath := filepath.Join(dir, "restore-state.json")
	result, err := RestoreQCOW2Snapshot(context.Background(), RestoreSnapshotRequest{
		SnapshotID:        "base",
		SnapshotDir:       snapshotDir,
		TargetDisk:        "/dev/test-disk",
		ConfirmTargetDisk: "/dev/test-disk",
		StatePath:         statePath,
		DryRun:            true,
	})
	if err != nil {
		t.Fatalf("RestoreQCOW2Snapshot() error = %v", err)
	}
	if result.Status != "dry-run" || result.Stage != "validated" || result.Progress != 100 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.OperationID == "" || result.Message == "" {
		t.Fatalf("result missing operation metadata: %+v", result)
	}
	stateBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state RestoreState
	if err := json.Unmarshal(stateBytes, &state); err != nil {
		t.Fatal(err)
	}
	if state.Status != "dry-run" || state.SnapshotID != "base" || state.TargetDisk != "/dev/test-disk" {
		t.Fatalf("unexpected persisted state: %+v", state)
	}
}

func TestRestoreQCOW2SnapshotRequiresDestructiveConfirmation(t *testing.T) {
	_, err := RestoreQCOW2Snapshot(context.Background(), RestoreSnapshotRequest{
		SnapshotID:        "base",
		SnapshotDir:       t.TempDir(),
		TargetDisk:        "/dev/test-disk",
		ConfirmTargetDisk: "/dev/test-disk",
		DryRun:            false,
		AllowDestructive:  false,
	})
	if err == nil {
		t.Fatal("RestoreQCOW2Snapshot() error = nil, want destructive confirmation refusal")
	}
	var runtimeErr *Error
	if !asRuntimeError(err, &runtimeErr) || runtimeErr.Code != "destructive-confirmation-required" {
		t.Fatalf("error = %T %v, want destructive-confirmation-required", err, err)
	}
}

type diskFakeRunner struct {
	calls       [][]string
	mountpoints string
	removable   string
}

func (f *diskFakeRunner) Run(_ context.Context, tool Tool, args ...string) (CommandResult, error) {
	f.calls = append(f.calls, append([]string{string(tool)}, args...))
	if tool == ToolLsblk {
		switch args[0] {
		case "-dnro":
			if f.removable != "" {
				return CommandResult{Stdout: f.removable}, nil
			}
			return CommandResult{Stdout: "0 sata\n"}, nil
		case "-dnpo":
			return CommandResult{Stdout: "disk\n"}, nil
		case "-bdno":
			return CommandResult{Stdout: "107374182400\n"}, nil
		case "-nrpo":
			return CommandResult{Stdout: f.mountpoints}, nil
		}
	}
	return CommandResult{}, nil
}

func TestExternalImportMediaCannotBeDeploymentTarget(t *testing.T) {
	for _, identity := range []string{"1 usb", "0 usb", "1"} {
		runner := &diskFakeRunner{removable: identity}
		err := validateTargetDisk(context.Background(), runner, "/dev/test-external", 1, "restore")
		var reported *Error
		if !asRuntimeError(err, &reported) || reported.Code != "target-is-external-media" {
			t.Errorf("source %q was not protected: %v", identity, err)
		}
	}
}

func TestValidateTargetDiskRejectsMountedBootMedium(t *testing.T) {
	runner := &diskFakeRunner{mountpoints: "\n/run/live/medium\n"}
	err := validateTargetDisk(context.Background(), runner, "/dev/sda", 1024, "materialize")
	var runtimeErr *Error
	if !asRuntimeError(err, &runtimeErr) || runtimeErr.Code != "target-disk-in-use" {
		t.Fatalf("error = %v, want target-disk-in-use", err)
	}
}

func TestWriteImageToDiskConvertsQCOW2ToRawDevice(t *testing.T) {
	runner := &diskFakeRunner{}
	if err := writeImageToDisk(context.Background(), runner, "/tci/systems/win/image.qcow2", "/dev/sdb", "materialize"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(runner.calls[0], " ")
	if got != "qemu-img convert -p -O raw /tci/systems/win/image.qcow2 /dev/sdb" {
		t.Fatalf("write command = %q", got)
	}
	for _, call := range runner.calls {
		if strings.Contains(call[0], "qemu-system") {
			t.Fatalf("materialization must not start a virtual machine: %v", call)
		}
	}
}

func TestBootEntriesWithLabelParsesEfibootmgr(t *testing.T) {
	listing := "BootCurrent: 0003\nBootOrder: 0003,0001\nBoot0001* Windows Boot Manager\tHD(1,GPT,abc)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)\nBoot000A* TCI Windows\tHD(1,GPT,def)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)\nBoot0003* Debian Live\n"
	got := bootEntriesWithLabel(listing, "TCI Windows")
	if len(got) != 1 || got[0] != "000A" {
		t.Fatalf("bootEntriesWithLabel() = %v, want [000A]", got)
	}
}

func asRuntimeError(err error, target **Error) bool {
	if err == nil {
		return false
	}
	value, ok := err.(*Error)
	if !ok {
		return false
	}
	*target = value
	return true
}

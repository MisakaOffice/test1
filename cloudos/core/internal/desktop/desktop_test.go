package desktop

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fakeDesktop struct {
	system                                        string
	personal                                      string
	offlineErr, checkErr, restoreErr, scheduleErr error
	events                                        []string
	captureErr                                    error
	beforeCapture                                 func() error
}

type restoreObserverDevice struct {
	*fakeDesktop
	restoreObserved func(context.Context, *os.File, string, func(string, int64, int64)) error
}

func (device restoreObserverDevice) RestoreWithProgress(ctx context.Context, input *os.File, digest string, report func(string, int64, int64)) error {
	return device.restoreObserved(ctx, input, digest, report)
}

func (device *fakeDesktop) Check(context.Context) error        { return device.checkErr }
func (device *fakeDesktop) CheckOffline(context.Context) error { return device.offlineErr }
func (device *fakeDesktop) Capture(_ context.Context, output *os.File, report func(done, total int64)) error {
	device.events = append(device.events, "capture")
	if device.beforeCapture != nil {
		if err := device.beforeCapture(); err != nil {
			return err
		}
	}
	total := int64(len(device.system))
	if report != nil && total > 0 {
		report(0, total)
	}
	count, err := output.WriteString(device.system)
	if report != nil && err == nil && device.captureErr == nil && total > 0 {
		report(int64(count), total)
	}
	return errors.Join(err, device.captureErr)
}
func (device *fakeDesktop) Restore(_ context.Context, input *os.File, digest string) error {
	device.events = append(device.events, "restore")
	data, err := io.ReadAll(input)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return errors.New("digest")
	}
	if device.restoreErr != nil {
		return device.restoreErr
	}
	device.system = string(data)
	return nil
}
func (device *fakeDesktop) Schedule(context.Context) error {
	device.events = append(device.events, "schedule")
	return device.scheduleErr
}

func fixture(t *testing.T) (Controller, *fakeDesktop) {
	t.Helper()
	device := &fakeDesktop{system: "A", personal: "my files"}
	return Controller{Directory: t.TempDir(), SystemID: "desktop-1", Binding: "registered-device-1", Device: device, Reboot: func(context.Context) error { device.events = append(device.events, "reboot"); return nil }}, device
}

func operation(t *testing.T, controller Controller, req Request) Reply {
	t.Helper()
	reply, err := controller.Do(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestKeepByDefaultThenPersistSpecificRestorePoint(t *testing.T) {
	controller, device := fixture(t)
	status := operation(t, controller, Request{Action: "desktop-status"})
	if status.Mode != "keep" || status.Baseline != "" || !status.Ready || !status.CanSnapshot || status.Snapshots == nil {
		t.Fatalf("status %+v", status)
	}
	operation(t, controller, Request{Action: "desktop-start"})
	if !slices.Equal(device.events, []string{"schedule", "reboot"}) {
		t.Fatal(device.events)
	}
	first := operation(t, controller, Request{Action: "desktop-create", Name: "第一节课"}).Snapshots[0]
	device.system = "B"
	second := operation(t, controller, Request{Action: "desktop-create", Name: "课后"})
	if len(second.Snapshots) != 2 || second.Baseline != "" {
		t.Fatal(second)
	}
	operation(t, controller, Request{Action: "desktop-mode", Mode: "restore", Snapshot: first.ID})
	device.events = nil
	device.system = "C"
	opened := controller
	read := operation(t, opened, Request{Action: "desktop-status"})
	if read.Mode != "restore" || read.Baseline != first.ID {
		t.Fatal(read)
	}
	operation(t, opened, Request{Action: "desktop-start"})
	if device.system != "A" || device.personal != "my files" || !slices.Equal(device.events, []string{"restore", "schedule", "reboot"}) {
		t.Fatal(device.events, device.system, device.personal)
	}
	operation(t, opened, Request{Action: "desktop-mode", Mode: "keep"})
	device.events = nil
	device.system = "D"
	operation(t, opened, Request{Action: "desktop-start"})
	if device.system != "D" || !slices.Equal(device.events, []string{"schedule", "reboot"}) {
		t.Fatal(device.events)
	}
	device.events = nil
	rolled := operation(t, opened, Request{Action: "desktop-rollback", Snapshot: first.ID})
	if rolled.Mode != "keep" || device.system != "A" || !slices.Equal(device.events, []string{"restore"}) {
		t.Fatal(rolled, device.events)
	}
}

func TestUnfinishedRollbackBlocksBootAcrossProcessesButCanRetry(t *testing.T) {
	controller, device := fixture(t)
	point := operation(t, controller, Request{Action: "desktop-create", Name: "Before"}).Snapshots[0]
	device.restoreErr = errors.New("interrupted")
	if _, err := controller.Do(context.Background(), Request{Action: "desktop-rollback", Snapshot: point.ID}); err == nil {
		t.Fatal("expected error")
	}
	device.events = nil
	reopened := controller
	read := operation(t, reopened, Request{Action: "desktop-status"})
	if read.Ready || read.Reason == "" {
		t.Fatal(read)
	}
	for _, req := range []Request{{Action: "desktop-start"}, {Action: "desktop-mode", Mode: "keep"}, {Action: "desktop-create", Name: "incomplete"}} {
		if _, err := reopened.Do(context.Background(), req); err == nil {
			t.Fatal(req)
		}
	}
	if len(device.events) > 0 {
		t.Fatal(device.events)
	}
	device.restoreErr = nil
	operation(t, reopened, Request{Action: "desktop-rollback", Snapshot: point.ID})
	if !operation(t, reopened, Request{Action: "desktop-status"}).Ready {
		t.Fatal("retry did not clear recovery guard")
	}
}

func TestBadSnapshotOrChangedBindingDoesNotTouchOrReboot(t *testing.T) {
	controller, device := fixture(t)
	point := operation(t, controller, Request{Action: "desktop-create", Name: "before"}).Snapshots[0]
	operation(t, controller, Request{Action: "desktop-mode", Mode: "restore", Snapshot: point.ID})
	device.events = nil
	if _, err := controller.Do(context.Background(), Request{Action: "desktop-mode", Mode: "restore", Snapshot: "unknown"}); err == nil {
		t.Fatal("accepted unknown snapshot")
	}
	bad := controller
	bad.Binding = "other-device"
	if _, err := bad.Do(context.Background(), Request{Action: "desktop-start"}); err == nil {
		t.Fatal("other device accepted existing policy")
	}
	entries, err := os.ReadDir(controller.Directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".image" {
			if err := os.WriteFile(filepath.Join(controller.Directory, entry.Name()), []byte("X"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := controller.Do(context.Background(), Request{Action: "desktop-start"}); err == nil {
		t.Fatal("accepted corrupt snapshot")
	}
	if len(device.events) != 0 {
		t.Fatal(device.events)
	}
}

func TestUnavailableDeviceOfflineAndScheduleFailure(t *testing.T) {
	controller, device := fixture(t)
	device.offlineErr = errors.New("Windows has not shut down cleanly")
	status := operation(t, controller, Request{Action: "desktop-status"})
	if !status.Ready || status.CanSnapshot {
		t.Fatal(status)
	}
	if _, err := controller.Do(context.Background(), Request{Action: "desktop-create", Name: "bad"}); err == nil {
		t.Fatal("captured live Windows session")
	}
	device.scheduleErr = errors.New("firmware changed")
	if _, err := controller.Do(context.Background(), Request{Action: "desktop-start"}); err == nil || slices.Contains(device.events, "reboot") {
		t.Fatal(err, device.events)
	}
	device.checkErr = errors.New("wrong disk")
	status = operation(t, controller, Request{Action: "desktop-status"})
	if status.Ready || status.CanSnapshot || status.Reason == "" {
		t.Fatal(status)
	}
}

func TestChangedNativeParentKeepsPolicyAndRejectsOldSnapBeforeWriting(t *testing.T) {
	controller, device := fixture(t)
	controller.Generation = "parent-one"
	first := operation(t, controller, Request{Action: "desktop-create", Name: "first"}).Snapshots[0]
	operation(t, controller, Request{Action: "desktop-mode", Mode: "restore", Snapshot: first.ID})
	controller.Generation = "parent-two"
	device.events = nil
	read := operation(t, controller, Request{Action: "desktop-status"})
	if read.Mode != "restore" || read.Ready || !read.CanSnapshot {
		t.Fatal(read)
	}
	for _, req := range []Request{{Action: "desktop-start"}, {Action: "desktop-rollback", Snapshot: first.ID}} {
		if _, err := controller.Do(context.Background(), req); err == nil {
			t.Fatal("wrong generation", req)
		}
	}
	if len(device.events) != 0 {
		t.Fatal(device.events)
	}
	if _, err := os.Stat(filepath.Join(controller.Directory, catalogName)); err != nil {
		t.Fatal(err)
	}
	operation(t, controller, Request{Action: "desktop-mode", Mode: "keep"})
	operation(t, controller, Request{Action: "desktop-start"})
	if !slices.Equal(device.events, []string{"schedule", "reboot"}) {
		t.Fatal(device.events)
	}
}

func TestInitialStatusRequiresNoCatalogOrWrites(t *testing.T) {
	controller, device := fixture(t)
	controller.Directory = filepath.Join(controller.Directory, "not-created")
	status := controller.InitialStatus(context.Background())
	if !status.Ready || status.Mode != "keep" || !status.CanSnapshot || len(device.events) != 0 {
		t.Fatal(status, device.events)
	}
	if _, err := os.Stat(controller.Directory); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestInterruptedCaptureNeverCommitsAndCorruptPolicyNeverDefaultsToKeep(t *testing.T) {
	controller, device := fixture(t)
	ctx := context.Background()
	device.captureErr = errors.New("repository full")
	if _, err := controller.Do(ctx, Request{Action: "desktop-create", Name: "incomplete"}); err == nil {
		t.Fatal("partial capture reported success")
	}
	entries, err := os.ReadDir(controller.Directory)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	device.captureErr = nil
	point := operation(t, controller, Request{Action: "desktop-create", Name: "baseline"}).Snapshots[0]
	operation(t, controller, Request{Action: "desktop-mode", Mode: "restore", Snapshot: point.ID})
	device.events = nil
	for _, jsonText := range []string{`{"format":1,"mode":"restore","mode":"keep"}`, `{"mode":"keep"}`, `{`} {
		if err = os.WriteFile(filepath.Join(controller.Directory, catalogName), []byte(jsonText), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = controller.Do(ctx, Request{Action: "desktop-start"}); err == nil || len(device.events) != 0 {
			t.Fatal(jsonText, err, device.events)
		}
	}
}

func TestDesktopCreateReportsProgressOnFixture(t *testing.T) {
	controller, device := fixture(t)
	device.system = "offline C: snapshot fixture"
	var events []string
	controller.Progress = func(phase string, done, total int64) {
		if done < 0 || done > total || total != int64(len(device.system)) {
			t.Fatalf("invalid %s progress: %d/%d", phase, done, total)
		}
		events = append(events, fmt.Sprintf("%s:%d", phase, done))
		state, err := openStore(controller.Directory, controller.SystemID, controller.Binding)
		if err != nil {
			t.Fatal(err)
		}
		defer state.root.Close()
		catalog, err := state.load()
		if err != nil {
			t.Fatal(err)
		}
		if phase == "finalize" && done == total {
			if len(catalog.Entries) != 1 || catalog.Entries[0].Size != total || catalog.Entries[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(device.system))) {
				t.Fatalf("completion before verified catalog publication: %+v", catalog)
			}
			file, err := state.openPoint(t.Context(), catalog.Entries[0], true, nil)
			if err != nil {
				t.Fatalf("completion before image publication: %v", err)
			}
			file.Close()
		} else if len(catalog.Entries) != 0 {
			t.Fatalf("catalog visible during %s %d/%d", phase, done, total)
		}
	}
	operation(t, controller, Request{Action: "desktop-create", Name: "fixture"})
	if !slices.Equal(events, []string{"capture:0", "capture:27", "verify:0", "verify:27", "finalize:0", "finalize:27"}) {
		t.Fatalf("unexpected progress sequence: %v", events)
	}
	events = nil
	for _, req := range []Request{{Action: "desktop-status"}, {Action: "desktop-mode", Mode: "keep"}, {Action: "desktop-start"}} {
		operation(t, controller, req)
	}
	if len(events) != 0 {
		t.Fatalf("operation without a restore emitted progress: %v", events)
	}
}

func TestDesktopStartReportsRestoreBeforeBootAndAfterCatalogConfirmation(t *testing.T) {
	controller, device := fixture(t)
	device.system = strings.Repeat("R", 3<<20)
	total := int64(len(device.system))
	point := operation(t, controller, Request{Action: "desktop-create", Name: "baseline"}).Snapshots[0]
	operation(t, controller, Request{Action: "desktop-mode", Mode: "restore", Snapshot: point.ID})
	device.events = nil
	device.system = "changed"
	controller.Device = restoreObserverDevice{fakeDesktop: device, restoreObserved: func(ctx context.Context, input *os.File, digest string, report func(string, int64, int64)) error {
		state := loadRestoreProgressCatalog(t, controller)
		if state.Pending != point.ID || report == nil {
			t.Fatalf("restore entered before pending catalog or without observer: %+v", state)
		}
		report("validate", 0, total)
		if err := device.Restore(ctx, input, digest); err != nil {
			return err
		}
		report("validate", total, total)
		report("readback", 0, total)
		report("readback", total, total)
		return nil
	}}
	var events []string
	controller.Progress = func(phase string, done, total int64) {
		events = append(events, fmt.Sprintf("%s:%d/%d", phase, done, total))
		if phase == "boot" || phase == "readback" && done == total {
			state := loadRestoreProgressCatalog(t, controller)
			if state.Pending != "" || state.Baseline != point.ID || (done == 1 && !slices.Equal(device.events, []string{"restore", "schedule", "reboot"})) {
				t.Fatalf("%s emitted before its verified boundary: %+v, device events %v", phase, state, device.events)
			}
		}
	}
	operation(t, controller, Request{Action: "desktop-start"})
	want := []string{"checksum:0/3145728", "checksum:1048576/3145728", "checksum:2097152/3145728", "checksum:3145728/3145728", "validate:0/3145728", "validate:3145728/3145728", "readback:0/3145728", "readback:3145728/3145728", "boot:0/1", "boot:1/1"}
	if !slices.Equal(events, want) || len(device.system) != int(total) {
		t.Fatalf("restore progress = %v, want %v; restored length = %d", events, want, len(device.system))
	}
}

func TestDesktopRestoreFailureDoesNotReportCompletionOrBoot(t *testing.T) {
	for _, stage := range []string{"checksum", "restore", "catalog", "schedule", "reboot"} {
		t.Run(stage, func(t *testing.T) {
			controller, device := fixture(t)
			point := operation(t, controller, Request{Action: "desktop-create", Name: "baseline"}).Snapshots[0]
			operation(t, controller, Request{Action: "desktop-mode", Mode: "restore", Snapshot: point.ID})
			device.events = nil
			failure := errors.New("fixture failure")
			var wantProgress, wantDevice []string
			switch stage {
			case "checksum":
				if err := os.WriteFile(filepath.Join(controller.Directory, point.ID+".image"), []byte("X"), 0600); err != nil {
					t.Fatal(err)
				}
				wantProgress = []string{"checksum:0/1"}
			case "restore":
				device.restoreErr = failure
				wantProgress = []string{"checksum:0/1", "checksum:1/1"}
				wantDevice = []string{"restore"}
			case "catalog":
				controller.Device = restoreObserverDevice{fakeDesktop: device, restoreObserved: func(ctx context.Context, input *os.File, digest string, report func(string, int64, int64)) error {
					if err := device.Restore(ctx, input, digest); err != nil {
						return err
					}
					report("readback", 0, 1)
					report("readback", 1, 1)
					path := filepath.Join(controller.Directory, catalogName)
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					return nil
				}}
				wantProgress = []string{"checksum:0/1", "checksum:1/1", "readback:0/1"}
				wantDevice = []string{"restore"}
			case "schedule":
				device.scheduleErr = failure
				wantProgress = []string{"checksum:0/1", "checksum:1/1", "boot:0/1"}
				wantDevice = []string{"restore", "schedule"}
			case "reboot":
				controller.Reboot = func(context.Context) error {
					device.events = append(device.events, "reboot")
					return failure
				}
				wantProgress = []string{"checksum:0/1", "checksum:1/1", "boot:0/1"}
				wantDevice = []string{"restore", "schedule", "reboot"}
			}
			var events []string
			controller.Progress = func(phase string, done, total int64) {
				events = append(events, fmt.Sprintf("%s:%d/%d", phase, done, total))
			}
			if _, err := controller.Do(t.Context(), Request{Action: "desktop-start"}); err == nil {
				t.Fatal("failing start reported success")
			}
			if !slices.Equal(events, wantProgress) || !slices.Equal(device.events, wantDevice) {
				t.Fatalf("progress = %v (%v expected), device events = %v (%v expected)", events, wantProgress, device.events, wantDevice)
			}
		})
	}
}

func loadRestoreProgressCatalog(t *testing.T, controller Controller) catalog {
	t.Helper()
	store, err := openStore(controller.Directory, controller.SystemID, controller.Binding)
	if err != nil {
		t.Fatal(err)
	}
	defer store.root.Close()
	state, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestDesktopCreateCatalogFailureDoesNotLeaveUnindexedImage(t *testing.T) {
	controller, device := fixture(t)
	stale := ".capture-s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	path := filepath.Join(controller.Directory, stale)
	if err := os.WriteFile(path, []byte("left by a different process"), 0600); err != nil {
		t.Fatal(err)
	}
	device.beforeCapture = func() error {
		return os.Mkdir(filepath.Join(controller.Directory, catalogName), 0700)
	}
	finalizing := false
	controller.Progress = func(phase string, done, total int64) {
		if phase == "finalize" {
			if done == total {
				t.Fatal("emitted completion despite catalog publication failure")
			}
			finalizing = true
		}
	}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-create", Name: "fixture"}); err == nil {
		t.Fatal("snapshot succeeded despite catalog publication failure")
	}
	entries, err := os.ReadDir(controller.Directory)
	if err != nil || len(entries) != 2 || entries[0].Name() != stale || entries[1].Name() != catalogName || !entries[1].IsDir() || !finalizing {
		t.Fatalf("failed publication should leave only preexisting files; got %v, %v; finalizing=%t", entries, err, finalizing)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "left by a different process" {
		t.Fatalf("unrelated stale file changed: %q, %v", data, err)
	}
}

func TestDesktopCreateRejectsTruncatedChecksumInput(t *testing.T) {
	controller, device := fixture(t)
	device.system = strings.Repeat("X", 3<<20)
	verifyEvents := 0
	controller.Progress = func(phase string, done, total int64) {
		if phase == "finalize" || phase == "verify" && done == total {
			t.Fatal("published or completed verification of a truncated image")
		}
		if phase != "verify" {
			return
		}
		verifyEvents++
		if total != int64(len(device.system)) {
			t.Fatalf("checksum total = %d", total)
		}
		if done == 0 {
			return
		}
		entries, err := os.ReadDir(controller.Directory)
		if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".capture-") {
			t.Fatalf("expected only an unpublished capture: %v, %v", entries, err)
		}
		if err := os.Truncate(filepath.Join(controller.Directory, entries[0].Name()), done); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-create", Name: "truncated"}); err == nil || !strings.Contains(err.Error(), "校验和") || verifyEvents != 2 {
		t.Fatalf("expected truncated readback to fail after streaming progress, got %v with %d checksum events", err, verifyEvents)
	}
	entries, err := os.ReadDir(controller.Directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed verification left snapshot files: %v, %v", entries, err)
	}
}

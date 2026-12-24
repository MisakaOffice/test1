package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/desktop"
	"clouddesktop/cloudos/core/internal/desktopvolume"
	"clouddesktop/cloudos/core/internal/nativevhd"
)

func TestDesktopFleetMetadataScope(t *testing.T) {
	updates := &desktop.ImageUpdates{LineageID: "family", V0SHA256: strings.Repeat("a", 64), ContentSHA256: strings.Repeat("b", 64)}
	installed := func(context.Context, string, desktop.Request, desktop.Progress) (desktop.Reply, error) {
		return desktop.Reply{ImageUpdates: updates}, nil
	}
	for _, step := range []struct {
		command, flag string
		visible       bool
	}{{"desktop-status", "", false}, {"desktop-status", "1", true}, {"desktop-start", "1", false}} {
		t.Setenv("CLOUDOS_FLEET_INVENTORY", step.flag)
		result, err := handleDesktop(t.Context(), step.command, []string{"--system-id", "main"}, io.Discard, installed)
		if err != nil {
			t.Fatal(err)
		}
		item := result.(desktop.Reply).ImageUpdates
		if (item.LineageID != "") != step.visible || (item.V0SHA256 != "") != step.visible || (item.ContentSHA256 != "") != step.visible || updates.LineageID != "family" {
			t.Fatal(step, item)
		}
	}
}

func TestDesktopArgsAreNarrowAndNeverAcceptTargets(t *testing.T) {
	for _, args := range [][]string{{"desktop-role", "--system-id", "lab"}, {"desktop-status", "--system-id", "../bad"}, {"desktop-status", "--system-id", "lab", "--system-id", "different"}, {"desktop-start", "--system-id", "lab", "--target", "/dev/sda"}, {"desktop-mode", "--system-id", "lab", "--mode", "restore"}, {"desktop-mode", "--system-id", "lab", "--mode", "keep", "--snapshot", "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, {"desktop-rollback", "--system-id", "lab", "--snapshot", "../../other"}, {"desktop-create", "--system-id", "lab", "--name", "bad\nname"}, {"desktop-start", "--system-id", "lab", "extra"}} {
		var out bytes.Buffer
		code := run(args, &out, &out)
		if code != 2 || !strings.Contains(out.String(), `"ok":false`) {
			t.Fatalf("%v: %d %s", args, code, out.String())
		}
	}
	var out bytes.Buffer
	if code := run([]string{"desktop-status", "--system-id", "no-such-deployed-system"}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	var reply struct {
		OK     bool `json:"ok"`
		Result struct {
			SystemID, Mode, Reason string
			Ready, CanSnapshot     bool
			Snapshots              []any
		}
	}
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil || !reply.OK || reply.Result.SystemID != "no-such-deployed-system" || reply.Result.Mode != "keep" || reply.Result.Ready || reply.Result.CanSnapshot || reply.Result.Snapshots == nil || reply.Result.Reason == "" {
		t.Fatal(out.String(), err)
	}
}

func TestSimpleMenuNeverInvokesDestructiveCompatibility(t *testing.T) {
	for _, command := range []string{"materialize", "native-reset", "desktop-start"} {
		if _, err := handleDesktop(context.Background(), command, []string{"--system-id", "lab", "--target-disk", "/dev/sda"}, nil, desktopInstalled); err == nil {
			t.Fatal(command)
		}
	}
}

func TestDesktopImageCLIAcceptsOnlyScopedOperations(t *testing.T) {
	for _, operation := range []string{"update", "resume", "publish", "discard", "rollback", "reclaim"} {
		var out bytes.Buffer
		called := false
		code := runWithDesktop([]string{"desktop-image", "--system-id", "lab", "--operation", operation}, &out, &out,
			func(_ context.Context, system string, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
				called = true
				if system != "lab" || req.Action != "desktop-image" || !req.Valid() || progress != nil {
					t.Fatalf("unexpected dispatch: %q %+v", system, req)
				}
				return desktop.Reply{SystemID: system}, nil
			})
		if !called || code != 0 || !strings.Contains(out.String(), `"ok":true`) {
			t.Fatalf("%s: %d %s", operation, code, &out)
		}
	}
	for _, args := range [][]string{
		{"desktop-image", "--system-id", "lab"},
		{"desktop-image", "--system-id", "../lab", "--operation", "update"},
		{"desktop-image", "--system-id", "lab", "--operation", "baseline-init"},
		{"desktop-image", "--system-id", "lab", "--operation", "keep"},
		{"desktop-image", "--system-id", "lab", "--operation", "update", "--operation", "resume"},
		{"desktop-image", "--system-id", "lab", "--operation", "update", "--target", "/dev/sda"},
		{"desktop-image", "--system-id", "lab", "--operation", "rollback", "--snapshot", "V0"},
		{"desktop-start", "--system-id", "lab", "--operation", "update"},
	} {
		var out bytes.Buffer
		code := runWithDesktop(args, &out, &out, func(context.Context, string, desktop.Request, desktop.Progress) (desktop.Reply, error) {
			t.Fatalf("dispatched invalid command %v", args)
			return desktop.Reply{}, nil
		})
		if code != 2 {
			t.Fatalf("%v: %d %s", args, code, &out)
		}
	}
}

type desktopFixture struct{ restoreErr error }

func (desktopFixture) Check(context.Context) error        { return nil }
func (desktopFixture) CheckOffline(context.Context) error { return nil }
func (desktopFixture) Capture(_ context.Context, file *os.File, report func(done, total int64)) error {
	const data = "fixture"
	if report != nil {
		report(0, int64(len(data)))
	}
	if _, err := io.WriteString(file, data); err != nil {
		return err
	}
	if report != nil {
		report(int64(len(data)), int64(len(data)))
	}
	return nil
}
func (device desktopFixture) Restore(context.Context, *os.File, string) error {
	return device.restoreErr
}
func (desktopFixture) Schedule(context.Context) error { return nil }

func TestDesktopCreateProgressUsesStderrOnly(t *testing.T) {
	dir := t.TempDir()
	installed := func(ctx context.Context, system string, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
		if (progress != nil) != (req.Action == "desktop-create" || req.Action == "desktop-start") {
			t.Fatalf("unexpected progress callback for %q", req.Action)
		}
		controller := desktop.Controller{Directory: dir, SystemID: system, Binding: "fixture", Device: desktopFixture{}, Progress: progress, Reboot: func(context.Context) error { return nil }}
		return controller.Do(ctx, req)
	}
	var stdout, stderr bytes.Buffer
	if code := runWithDesktop([]string{"desktop-create", "--system-id", "lab", "--name", "fixture"}, &stdout, &stderr, installed); code != 0 {
		t.Fatalf("exit %d: %s", code, &stdout)
	}
	var result struct {
		OK     bool
		Result desktop.Reply
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || !result.OK || len(result.Result.Snapshots) != 1 || bytes.Count(stdout.Bytes(), []byte{'\n'}) != 1 {
		t.Fatalf("stdout is not a single snapshot reply: %q, %v", &stdout, err)
	}
	const want = `{"event":"snapshot-progress","phase":"capture","done":0,"total":7}
{"event":"snapshot-progress","phase":"capture","done":7,"total":7}
{"event":"snapshot-progress","phase":"verify","done":0,"total":7}
{"event":"snapshot-progress","phase":"verify","done":7,"total":7}
{"event":"snapshot-progress","phase":"finalize","done":0,"total":7}
{"event":"snapshot-progress","phase":"finalize","done":7,"total":7}
`
	if stderr.String() != want {
		t.Fatalf("unexpected stderr: %q", &stderr)
	}
	for _, args := range [][]string{
		{"desktop-status"}, {"desktop-mode", "--mode", "keep"}, {"desktop-start"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := runWithDesktop(append(args, "--system-id", "lab"), &stdout, &stderr, installed); code != 0 || stderr.Len() != 0 {
			t.Fatalf("%v: exit %d, stderr %q, stdout %q", args, code, &stderr, &stdout)
		}
	}
}

func TestDesktopRestoreProgressUsesStderrOnly(t *testing.T) {
	dir := t.TempDir()
	device := desktopFixture{}
	installed := func(ctx context.Context, system string, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
		controller := desktop.Controller{Directory: dir, SystemID: system, Binding: "fixture", Device: device, Progress: progress, Reboot: func(context.Context) error { return nil }}
		return controller.Do(ctx, req)
	}
	var stdout, stderr bytes.Buffer
	runOperation := func(args ...string) desktop.Reply {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		if code := runWithDesktop(append(args, "--system-id", "lab"), &stdout, &stderr, installed); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, &stdout)
		}
		var reply struct {
			Protocol int
			OK       bool
			Command  string
			Result   desktop.Reply
		}
		if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil || reply.Protocol != 1 || !reply.OK || reply.Command != args[0] || bytes.Count(stdout.Bytes(), []byte{'\n'}) != 1 {
			t.Fatalf("%v: stdout must remain a single protocol-1 reply: %q, %v", args, &stdout, err)
		}
		return reply.Result
	}
	point := runOperation("desktop-create", "--name", "fixture").Snapshots[0].ID
	runOperation("desktop-mode", "--mode", "restore", "--snapshot", point)
	const checksum = `{"event":"restore-progress","phase":"checksum","done":0,"total":7}
{"event":"restore-progress","phase":"checksum","done":7,"total":7}
`
	const boot = `{"event":"restore-progress","phase":"boot","done":0,"total":1}
{"event":"restore-progress","phase":"boot","done":1,"total":1}
`
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"desktop-rollback", "--snapshot", point}, checksum},
		{[]string{"desktop-start"}, checksum + boot},
	} {
		runOperation(test.args...)
		if stderr.String() != test.want {
			t.Errorf("%v: got stderr %q, want %q", test.args, &stderr, test.want)
		}
	}
	device.restoreErr = fmt.Errorf("fixture interrupted restore")
	stdout.Reset()
	stderr.Reset()
	code := runWithDesktop([]string{"desktop-start", "--system-id", "lab"}, &stdout, &stderr, installed)
	var failure responseEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &failure); err != nil || code != 1 || failure.Protocol != 1 || failure.OK || failure.Error == nil || stderr.String() != checksum {
		t.Fatalf("failed start: exit %d, stdout %q, stderr %q, decode error %v", code, &stdout, &stderr, err)
	}
}

func TestDesktopRestoreProgressWriterOnlyEmitsValidPhases(t *testing.T) {
	installed := func(_ context.Context, _ string, _ desktop.Request, report desktop.Progress) (desktop.Reply, error) {
		if report == nil {
			return desktop.Reply{}, fmt.Errorf("restore progress callback is missing")
		}
		report("capture", 0, 100)
		report("validate", 0, 100)
		report("validate", 100, 100)
		report("apply", 0, 100)
		report("apply", 100, 100)
		report("flush", 0, 2)
		report("flush", 0, 1)
		report("flush", 1, 1)
		report("checksum", 0, 80)
		report("readback", 0, 100)
		report("readback", 100, 100)
		report("boot", 0, 1)
		report("boot", 1, 1)
		return desktop.Reply{}, nil
	}
	var stdout, stderr bytes.Buffer
	args := []string{"desktop-rollback", "--system-id", "lab", "--snapshot", "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	if code := runWithDesktop(args, &stdout, &stderr, installed); code != 0 {
		t.Fatalf("exit %d: %s", code, &stdout)
	}
	const want = `{"event":"restore-progress","phase":"validate","done":0,"total":100}
{"event":"restore-progress","phase":"validate","done":100,"total":100}
{"event":"restore-progress","phase":"apply","done":0,"total":100}
{"event":"restore-progress","phase":"apply","done":100,"total":100}
{"event":"restore-progress","phase":"flush","done":0,"total":1}
{"event":"restore-progress","phase":"flush","done":1,"total":1}
{"event":"restore-progress","phase":"readback","done":0,"total":100}
{"event":"restore-progress","phase":"readback","done":100,"total":100}
`
	if stderr.String() != want {
		t.Fatalf("unexpected stderr: %q", &stderr)
	}
}

func TestSnapshotProgressThrottlesAndBoundsRecords(t *testing.T) {
	var output bytes.Buffer
	clock := time.Unix(0, 0)
	report := snapshotProgressWriter(&output, func() time.Time { return clock })
	const total = 1 << 20
	report("capture", 0, total)
	report("capture", total/2, total)
	if bytes.Count(output.Bytes(), []byte{'\n'}) != 1 {
		t.Fatalf("emitted too soon: %q", &output)
	}
	for done := int64(1); done < total; done++ {
		clock = clock.Add(snapshotProgressInterval)
		report("capture", done, total)
	}
	report("capture", total, total)
	if lines := bytes.Count(output.Bytes(), []byte{'\n'}); lines != snapshotProgressSteps+1 {
		t.Fatalf("expected a bounded number of capture events, got %d", lines)
	}
	previous := output.Len()
	for _, invalid := range []snapshotProgressEvent{
		{Phase: "verify", Done: -1, Total: total}, {Phase: "verify", Done: total + 1, Total: total},
		{Phase: "verify", Total: 0}, {Phase: "verify", Total: maxSnapshotProgressBytes + 1},
		{Phase: "unknown", Total: total}, {Phase: "capture", Done: total, Total: total},
	} {
		report(invalid.Phase, invalid.Done, invalid.Total)
	}
	if output.Len() != previous {
		t.Fatal("invalid or duplicate progress was emitted")
	}
	report("verify", 0, maxSnapshotProgressBytes)
	report("verify", maxSnapshotProgressBytes, maxSnapshotProgressBytes)
	if !strings.HasSuffix(output.String(), `{"event":"snapshot-progress","phase":"verify","done":9007199254740991,"total":9007199254740991}`+"\n") {
		t.Fatal("missing exact maximum safe integer")
	}
}

func TestDesktopCreateSpaceFailuresKeepStructuredStdout(t *testing.T) {
	for _, cause := range []error{syscall.ENOSPC, syscall.EDQUOT, desktopvolume.ErrRepositorySpace, nativevhd.ErrCapacity} {
		t.Run(cause.Error(), func(t *testing.T) {
			installed := func(_ context.Context, _ string, _ desktop.Request, _ desktop.Progress) (desktop.Reply, error) {
				return desktop.Reply{}, fmt.Errorf("write fixture: %w", cause)
			}
			var stdout, stderr bytes.Buffer
			code := runWithDesktop([]string{"desktop-create", "--system-id", "lab", "--name", "fixture"}, &stdout, &stderr, installed)
			var result responseEnvelope
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || code != 1 || result.OK || result.Error == nil || result.Error.Code != "insufficient-space" ||
				!strings.Contains(result.Error.Message, cause.Error()) || stderr.Len() != 0 {
				t.Fatalf("exit %d, stdout %s, stderr %s, error %v", code, &stdout, &stderr, err)
			}
		})
	}
}

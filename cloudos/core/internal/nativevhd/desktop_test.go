package nativevhd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestDesktopCaptureAndRepeatedRestoreWithEqualStamps(t *testing.T) {
	manager, selection, state := preparedFixture(t)
	writeWorkingPayload(t, state.ActivePath, []byte("checkpoint payload"))
	checkpoint := readImage(t, state.ActivePath)
	manifestPath := filepath.Join(filepath.Dir(state.ActivePath), currentName)
	manifest, base, blank := readImage(t, manifestPath), readImage(t, state.BasePath), readImage(t, state.BlankPath)
	output := desktopTestFile(t, nil)
	if _, err := output.Seek(17, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if err := manager.CaptureDesktop(t.Context(), selection, output); err != nil {
		t.Fatal(err)
	}
	if actual := readImage(t, output.Name()); !bytes.Equal(actual, checkpoint) {
		t.Fatal("capture did not produce a byte-for-byte child")
	}
	if offset, err := output.Seek(0, io.SeekCurrent); err != nil || offset != 17 {
		t.Fatalf("capture changed the caller's file offset: %d, %v", offset, err)
	}
	writeImageAt(t, state.ActivePath, 4*vhdx.MiB, []byte("later working data"))
	previous := readImage(t, state.ActivePath)
	input, err := os.Open(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := input.Seek(0, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	if err := manager.RestoreDesktop(t.Context(), selection, input, desktopTestSHA(checkpoint)); err != nil {
		t.Fatalf("restore failed when bytes differ but both header GUIDs match: %v", err)
	}
	if actual := readImage(t, state.ActivePath); !bytes.Equal(actual, checkpoint) {
		t.Fatal("restore did not install the checkpoint bytes")
	}
	if offset, err := input.Seek(0, io.SeekCurrent); err != nil || offset != int64(len(checkpoint)) {
		t.Fatalf("restore changed the caller's file offset: %d, %v", offset, err)
	}
	backups := desktopTestBackups(t, state.ActivePath)
	if len(backups) != 1 || !bytes.Equal(readImage(t, backups[0]), previous) {
		t.Fatal("restore did not retain the previous child bytes")
	}
	manager.OtherReservedBytes = math.MaxUint64
	if err := manager.RestoreDesktop(t.Context(), selection, input, desktopTestSHA(checkpoint)); err != nil {
		t.Fatalf("restoring identical bytes should not need additional space: %v", err)
	}
	if len(desktopTestBackups(t, state.ActivePath)) != 1 || !bytes.Equal(readImage(t, state.ActivePath), checkpoint) {
		t.Fatal("repeated restore changed the active bytes or created another backup")
	}
	for _, item := range []struct {
		path string
		data []byte
	}{{manifestPath, manifest}, {state.BasePath, base}, {state.BlankPath, blank}} {
		if !bytes.Equal(readImage(t, item.path), item.data) {
			t.Fatalf("capture or restore changed %q", item.path)
		}
	}
}

func TestDesktopNativeCaptureReportsExactChildBytes(t *testing.T) {
	manager, selection, state := preparedFixture(t)
	writeWorkingPayload(t, state.ActivePath, []byte("native capture fixture"))
	want := readImage(t, state.ActivePath)
	size := int64(len(want))
	output := desktopTestFile(t, nil)
	if _, err := output.Seek(17, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var last int64 = -1
	progressEvents := 0
	var checks []int64
	options := DesktopCaptureOptions{
		CheckSpace: func(size int64) error {
			checks = append(checks, size)
			return nil
		},
		Progress: func(done, total int64) {
			if total != size || done <= last || done > total || (progressEvents == 0 && done != 0) {
				t.Fatalf("invalid native capture progress: %d/%d after %d; want total %d", done, total, last, size)
			}
			info, err := output.Stat()
			if err != nil || info.Size() != done {
				t.Fatalf("reported %d before copy, output %+v, %v", done, info, err)
			}
			if done == total && len(checks) != 2 {
				t.Fatal("completed capture before rechecking repository reserve")
			}
			last = done
			progressEvents++
		},
	}
	if err := manager.CaptureDesktopWithOptions(t.Context(), selection, output, options); err != nil {
		t.Fatal(err)
	}
	if last != size || progressEvents < 3 || len(checks) != 2 || checks[0] != size || checks[1] != 0 {
		t.Fatalf("progress ended at %d with %d events, reserve checks %v", last, progressEvents, checks)
	}
	if actual := readImage(t, output.Name()); !bytes.Equal(actual, want) {
		t.Fatal("progress-enabled capture changed the VHDX bytes")
	}
	if offset, err := output.Seek(0, io.SeekCurrent); err != nil || offset != 17 {
		t.Fatalf("progress-enabled capture changed the caller's offset: %d, %v", offset, err)
	}
}

func TestDesktopNativeCaptureReserveFailureDoesNotComplete(t *testing.T) {
	manager, selection, _ := preparedFixture(t)
	for _, when := range []string{"before-copy", "after-sync"} {
		t.Run(when, func(t *testing.T) {
			output := desktopTestFile(t, nil)
			options := DesktopCaptureOptions{
				CheckSpace: func(size int64) error {
					if when == "before-copy" || size == 0 {
						return ErrCapacity
					}
					return nil
				},
				Progress: func(done, total int64) {
					if when == "before-copy" || done == total {
						t.Fatalf("unexpected progress after capacity failure: %d/%d", done, total)
					}
				},
			}
			if err := manager.CaptureDesktopWithOptions(t.Context(), selection, output, options); !errors.Is(err, ErrCapacity) {
				t.Fatalf("capture capacity error: %v", err)
			}
			if info, err := output.Stat(); err != nil || info.Size() != 0 {
				t.Fatalf("failed capture retained output: %+v, %v", info, err)
			}
		})
	}
}

func TestDesktopRequiresExistingExactSelection(t *testing.T) {
	input := desktopTestFile(t, []byte("snapshot"))
	output := desktopTestFile(t, nil)
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	selection := Selection{SystemID: "lab-desktop", Version: "v1", Role: "guest"}
	if err := manager.CaptureDesktop(t.Context(), selection, output); !errors.Is(err, ErrNotActive) {
		t.Fatalf("capture without an active desktop: %v", err)
	}
	if err := manager.RestoreDesktop(t.Context(), selection, input, desktopTestSHA([]byte("snapshot"))); !errors.Is(err, ErrNotActive) {
		t.Fatalf("restore without an active desktop: %v", err)
	}
	if entries, err := os.ReadDir(manager.Root); err != nil || len(entries) != 0 {
		t.Fatalf("a checkpoint operation initialized the cache: %v, %v", entries, err)
	}
	manager, selection, state := preparedFixture(t)
	original := readImage(t, state.ActivePath)
	for _, other := range []Selection{
		{selection.SystemID, selection.Version, "admin"},
		{selection.SystemID, "other-version", selection.Role},
		{selection.SystemID, selection.Version, "not-a-role"},
	} {
		captureErr := manager.CaptureDesktop(t.Context(), other, output)
		restoreErr := manager.RestoreDesktop(t.Context(), other, input, desktopTestSHA([]byte("snapshot")))
		if captureErr == nil || restoreErr == nil || (other.valid() && (!errors.Is(captureErr, ErrNotActive) || !errors.Is(restoreErr, ErrNotActive))) {
			t.Errorf("checkpoint accepted the wrong selection %+v: capture %v, restore %v", other, captureErr, restoreErr)
		}
	}
	if len(readImage(t, output.Name())) != 0 || !bytes.Equal(readImage(t, state.ActivePath), original) {
		t.Fatal("selection rejection changed active or output bytes")
	}
}

func TestDesktopRejectsUnsafeHandlesAndUnverifiedImages(t *testing.T) {
	for _, scenario := range []string{"nonempty output", "active alias", "hard linked", "directory", "oversized input", "wrong digest", "wrong digest on no-op", "wrong parent", "active BAT", "snapshot BAT", "snapshot log", "active stamp", "snapshot stamp", "modified base"} {
		t.Run(scenario, func(t *testing.T) {
			manager, selection, state := preparedFixture(t)
			writeWorkingPayload(t, state.ActivePath, []byte("original"))
			snapshot := readImage(t, state.ActivePath)
			copy(snapshot[4*vhdx.MiB:], "snapshot")
			input := desktopTestFile(t, snapshot)
			output := desktopTestFile(t, nil)
			active, err := vhdx.Inspect(state.ActivePath)
			if err != nil {
				t.Fatal(err)
			}
			var rejectCapture, rejectRestore bool
			expected := desktopTestSHA(snapshot)
			switch scenario {
			case "nonempty output":
				output = desktopTestFile(t, []byte("do not overwrite"))
				rejectCapture = true
			case "active alias":
				file, err := os.OpenFile(state.ActivePath, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				input, output = file, file
				expected = desktopTestSHA(readImage(t, state.ActivePath))
				rejectCapture, rejectRestore = true, true
			case "hard linked":
				for _, file := range []*os.File{input, output} {
					if err := os.Link(file.Name(), file.Name()+".alias"); err != nil {
						t.Fatal(err)
					}
				}
				rejectCapture, rejectRestore = true, true
			case "directory":
				file, err := os.Open(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				input, output = file, file
				rejectCapture, rejectRestore = true, true
			case "oversized input":
				limit := childSpace(active.VirtualDiskSize, active.LogicalSectorSize, vhdx.MiB) + maxDesktopPadding
				if err := input.Truncate(int64(limit + 1)); err != nil {
					t.Fatal(err)
				}
				rejectRestore = true
			case "wrong digest", "wrong digest on no-op":
				expected = desktopTestSHA([]byte("some other bytes"))
				if scenario == "wrong digest on no-op" {
					expected = desktopTestSHA(readImage(t, state.ActivePath))
				}
				rejectRestore = true
			case "wrong parent":
				_, _, other := preparedFixture(t)
				snapshot = readImage(t, other.ActivePath)
				input = desktopTestFile(t, snapshot)
				expected = desktopTestSHA(snapshot)
				rejectRestore = true
			case "active BAT", "snapshot BAT":
				entry := binary.LittleEndian.AppendUint64(nil, active.MetadataOffset|vhdx.PayloadBlockFullyPresent)
				if scenario == "active BAT" {
					writeImageAt(t, state.ActivePath, int64(active.BATOffset), entry)
					rejectCapture, rejectRestore = true, true
				} else {
					copy(snapshot[active.BATOffset:], entry)
					input = desktopTestFile(t, snapshot)
					expected = desktopTestSHA(snapshot)
					rejectRestore = true
				}
			case "snapshot log", "active stamp", "snapshot stamp":
				const offset = 128 * vhdx.KiB
				header := snapshot[offset : offset+4*vhdx.KiB]
				if scenario == "snapshot log" {
					header[48] = 1
				} else {
					clear(header[16:32])
				}
				clear(header[4:8])
				binary.LittleEndian.PutUint32(header[4:], crc32.Checksum(header, crc32.MakeTable(crc32.Castagnoli)))
				if scenario == "active stamp" {
					writeImageAt(t, state.ActivePath, offset, header)
					rejectCapture = true
				} else {
					input = desktopTestFile(t, snapshot)
					expected = desktopTestSHA(snapshot)
				}
				rejectRestore = true
			case "modified base":
				if err := os.Chmod(state.BasePath, 0o600); err != nil {
					t.Fatal(err)
				}
				writeImageAt(t, state.BasePath, 4*vhdx.MiB, []byte("modified base payload"))
				rejectCapture, rejectRestore = true, true
			}
			original := readImage(t, state.ActivePath)
			if rejectCapture {
				var before []byte
				if scenario != "directory" {
					before = readImage(t, output.Name())
				}
				if err := manager.CaptureDesktop(t.Context(), selection, output); err == nil {
					t.Fatal("unsafe capture succeeded")
				}
				if scenario != "directory" && !bytes.Equal(readImage(t, output.Name()), before) {
					t.Fatal("failed validation changed the capture output")
				}
			}
			if rejectRestore {
				if err := manager.RestoreDesktop(t.Context(), selection, input, expected); err == nil {
					t.Fatal("unsafe restore succeeded")
				}
			}
			if !bytes.Equal(readImage(t, state.ActivePath), original) || len(desktopTestBackups(t, state.ActivePath)) != 0 {
				t.Fatal("rejected checkpoint operation changed the active child or left a backup")
			}
			for _, name := range []string{journalName, nextName, desktopStageName} {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(state.ActivePath), name)); !os.IsNotExist(err) {
					t.Fatalf("rejected restore left %q: %v", name, err)
				}
			}
		})
	}
}

func TestDesktopHonorsContextAndCapacity(t *testing.T) {
	manager, selection, state := preparedFixture(t)
	writeWorkingPayload(t, state.ActivePath, []byte("checkpoint"))
	snapshot := readImage(t, state.ActivePath)
	input, output := desktopTestFile(t, snapshot), desktopTestFile(t, nil)
	writeImageAt(t, state.ActivePath, 4*vhdx.MiB, []byte("new state"))
	previous := readImage(t, state.ActivePath)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, operation := range []func(context.Context) error{
		func(ctx context.Context) error { return manager.CaptureDesktop(ctx, selection, output) },
		func(ctx context.Context) error {
			return manager.RestoreDesktop(ctx, selection, input, desktopTestSHA(snapshot))
		},
	} {
		if err := operation(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled operation: %v", err)
		}
	}
	manager.OtherReservedBytes = math.MaxUint64
	if err := manager.CaptureDesktop(t.Context(), selection, output); !errors.Is(err, ErrCapacity) {
		t.Errorf("capture with overcommitted space: %v", err)
	}
	if err := manager.RestoreDesktop(t.Context(), selection, input, desktopTestSHA(snapshot)); !errors.Is(err, ErrCapacity) {
		t.Errorf("restore with overcommitted space: %v", err)
	}
	if len(readImage(t, output.Name())) != 0 || !bytes.Equal(readImage(t, state.ActivePath), previous) {
		t.Fatal("cancellation or capacity rejection changed output or active bytes")
	}
}

func TestDesktopRecoverEqualStampsAtCommitBoundaries(t *testing.T) {
	for phase, label := range []string{"journaled", "old-linked", "new-installed"} {
		t.Run(label, func(t *testing.T) {
			manager, selection, state, entry, before, after := interruptedDesktopRestore(t, phase)
			input, output := desktopTestFile(t, after), desktopTestFile(t, nil)
			if err := manager.RestoreDesktop(t.Context(), selection, input, entry.AfterSHA256); !errors.Is(err, ErrRecoveryPending) {
				t.Fatalf("restore did not refuse the pending journal: %v", err)
			}
			if err := manager.CaptureDesktop(t.Context(), selection, output); !errors.Is(err, ErrRecoveryPending) {
				t.Fatalf("capture did not refuse the pending journal: %v", err)
			}
			if _, err := manager.CurrentSelection(t.Context()); !errors.Is(err, ErrRecoveryPending) {
				t.Fatalf("discovery did not refuse the pending journal: %v", err)
			}
			result, err := manager.Recover(t.Context())
			if err != nil || !result.Active || !result.Verified || result.Current == nil || *result.Current != selection {
				t.Fatalf("could not recover the desktop restore: %+v, %v", result, err)
			}
			if result.RecoveryPath != filepath.Join(filepath.Dir(state.ActivePath), entry.preserved()) ||
				!bytes.Equal(readImage(t, result.RecoveryPath), before) || !bytes.Equal(readImage(t, state.ActivePath), after) {
				t.Fatal("restore recovery did not retain the exact before and after bytes")
			}
			for _, name := range []string{journalName, desktopStageName} {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(state.ActivePath), name)); !os.IsNotExist(err) {
					t.Fatalf("restore recovery left %q: %v", name, err)
				}
			}
			if err := manager.RestoreDesktop(t.Context(), selection, input, entry.AfterSHA256); err != nil {
				t.Fatalf("retry after recovery: %v", err)
			}
			if len(desktopTestBackups(t, state.ActivePath)) != 1 {
				t.Fatal("retry after recovery created another backup")
			}
		})
	}
}

func TestDesktopRecoverRefusesAmbiguousState(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		phase int
	}{
		{"orphan stage", 0}, {"changed stage", 0}, {"changed active", 0}, {"duplicate parked child", 0}, {"unrelated preservation file", 0},
		{"missing backup", 2}, {"changed backup", 2}, {"insufficient reserve", 0},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			manager, selection, state, entry, before, _ := interruptedDesktopRestore(t, scenario.phase)
			dir := filepath.Dir(state.ActivePath)
			stage := filepath.Join(dir, desktopStageName)
			journal := filepath.Join(dir, journalName)
			backup := filepath.Join(dir, entry.preserved())
			switch scenario.name {
			case "orphan stage":
				if err := os.Remove(journal); err != nil {
					t.Fatal(err)
				}
			case "changed stage":
				writeImageAt(t, stage, 4*vhdx.MiB, []byte("changed stage, same GUIDs"))
			case "changed active":
				writeImageAt(t, state.ActivePath, 4*vhdx.MiB, []byte("changed active, same GUIDs"))
			case "duplicate parked child":
				if err := os.WriteFile(filepath.Join(dir, parkedName(selection)), before, 0o600); err != nil {
					t.Fatal(err)
				}
			case "unrelated preservation file":
				if err := os.WriteFile(backup, before, 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing backup":
				if err := os.Remove(backup); err != nil {
					t.Fatal(err)
				}
			case "changed backup":
				writeImageAt(t, backup, 4*vhdx.MiB, []byte("changed backup, same GUIDs"))
			case "insufficient reserve":
				manager.OtherReservedBytes = math.MaxUint64
			}
			paths := []string{stage, journal, backup, state.ActivePath}
			expected := make(map[string][]byte)
			for _, path := range paths {
				data, err := os.ReadFile(path)
				if err == nil {
					expected[path] = data
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			if _, err := manager.Recover(t.Context()); !errors.Is(err, ErrRecoveryPending) ||
				(scenario.name == "insufficient reserve" && !errors.Is(err, ErrCapacity)) {
				t.Fatalf("unsafe recovery did not stop: %v", err)
			}
			for _, path := range paths {
				data, err := os.ReadFile(path)
				want, existed := expected[path]
				if (existed && (err != nil || !bytes.Equal(data, want))) || (!existed && !os.IsNotExist(err)) {
					t.Fatalf("unsafe recovery changed %q: %v", path, err)
				}
			}
		})
	}
}

func interruptedDesktopRestore(t *testing.T, phase int) (Manager, Selection, Status, journal, []byte, []byte) {
	t.Helper()
	manager, selection, state := preparedFixture(t)
	writeWorkingPayload(t, state.ActivePath, []byte("saved checkpoint"))
	after := readImage(t, state.ActivePath)
	writeImageAt(t, state.ActivePath, 4*vhdx.MiB, []byte("working changes"))
	before := readImage(t, state.ActivePath)
	cache, err := manager.open(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.close()
	if err := os.WriteFile(cache.bootPath(desktopStageName), after, 0o600); err != nil {
		t.Fatal(err)
	}
	child, err := cache.inspectChild(activeName, 1)
	if err != nil {
		t.Fatal(err)
	}
	entry := journal{
		Schema: restoreJournalSchema, ID: rand.Text(), From: &selection, To: selection, Before: stamp(child), After: stamp(child),
		BeforeSHA256: desktopTestSHA(before), AfterSHA256: desktopTestSHA(after),
	}
	if err := writeJSON(cache.boot, journalName, entry, false); err != nil {
		t.Fatal(err)
	}
	if phase > 0 {
		if err := cache.preserveCurrent(t.Context(), entry); err != nil {
			t.Fatal(err)
		}
	}
	if phase > 1 {
		if err := cache.boot.Rename(desktopStageName, activeName); err != nil {
			t.Fatal(err)
		}
	}
	return manager, selection, state, entry, before, after
}

func desktopTestFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "checkpoint-*.vhdx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func desktopTestSHA(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func desktopTestBackups(t *testing.T, active string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(active), "recovery-*.vhdx"))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

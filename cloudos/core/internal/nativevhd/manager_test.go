package nativevhd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func fixedFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixed.vhdx")
	if err := vhdx.Create(path, vhdx.CreateOptions{VirtualDiskSize: vhdx.MiB, BlockSize: vhdx.MiB}); err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteAt([]byte{1}, int64(info.MetadataOffset)+64*vhdx.KiB+4); err != nil {
		t.Fatal(err)
	}
	payload := uint64(info.FileSize)
	if _, err := file.WriteAt(binary.LittleEndian.AppendUint64(nil, payload|vhdx.PayloadBlockFullyPresent), int64(info.BATOffset)); err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(int64(payload) + vhdx.MiB); err != nil {
		t.Fatal(err)
	}
	return path
}

func readImage(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeImageAt(t *testing.T, path string, offset int64, contents []byte) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteAt(contents, offset); err != nil {
		t.Fatal(err)
	}
}

func preparedFixture(t *testing.T) (Manager, Selection, Status) {
	t.Helper()
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	selection := Selection{SystemID: "lab-desktop", Version: "v1", Role: "guest"}
	status, err := manager.Prepare(t.Context(), selection, fixedFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	return manager, selection, status
}

func TestSelectPreservesRolesAndVersionsAndResetKeepsRecovery(t *testing.T) {
	manager, guest, first := preparedFixture(t)
	root, err := filepath.EvalSymlinks(manager.Root)
	if err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root, "Boot", "active.vhdx")
	if !first.Active || !first.Cached || !first.Prepared || !first.Verified || first.ActivePath != active || first.ChildPath != active || len(first.BaseSHA256) != 64 {
		t.Fatalf("incomplete prepare status: %+v", first)
	}
	if err := vhdx.VerifyChild(first.BasePath, first.ChildPath); err != nil {
		t.Fatal(err)
	}
	if err := vhdx.VerifyChild(first.BasePath, first.BlankPath); err != nil {
		t.Fatal(err)
	}
	wantBase := filepath.Join(filepath.Dir(active), "base-"+guest.BaseKey()+".vhdx")
	if first.BasePath != wantBase {
		t.Fatalf("base is not the Boot sibling: got %q, want %q", first.BasePath, wantBase)
	}
	assertSiblingLocator(t, first.ActivePath, guest)
	assertSiblingLocator(t, first.BlankPath, guest)
	if _, err := os.Stat(filepath.Join(root, "Bases", guest.BaseKey(), "base.vhdx")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("legacy base path still exists: %v", err)
	}
	userData := filepath.Join(manager.Root, "UserData")
	if err := os.Mkdir(userData, 0o755); err != nil {
		t.Fatal(err)
	}
	personal := filepath.Join(userData, "personal.vhdx")
	if err := os.WriteFile(personal, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeWorkingPayload(t, active, []byte("guest changes"))
	guestBytes := readImage(t, active)
	admin := guest
	admin.Role = "admin"
	if status, err := manager.Status(t.Context(), admin); err != nil || !status.Cached || status.Prepared || status.Active {
		t.Fatalf("expected a cached, unused role: %+v, %v", status, err)
	}
	if status, err := manager.Select(t.Context(), admin); err != nil || !status.Active || status.BasePath != first.BasePath {
		t.Fatalf("select admin: %+v, %v", status, err)
	}
	writeWorkingPayload(t, active, []byte("admin changes"))
	adminBytes := readImage(t, active)
	v2 := guest
	v2.Version = "v2"
	if status, err := manager.Prepare(t.Context(), v2, fixedFixture(t)); err != nil || !status.Active || status.BasePath == first.BasePath {
		t.Fatalf("prepare v2: %+v, %v", status, err)
	}
	guestParked, err := manager.Status(t.Context(), guest)
	if err != nil || guestParked.Active || !guestParked.Prepared || !bytes.Equal(readImage(t, guestParked.ChildPath), guestBytes) {
		t.Fatalf("guest child was not parked: %+v, %v", guestParked, err)
	}
	assertSiblingLocator(t, guestParked.ChildPath, guest)
	if _, err := manager.Select(t.Context(), admin); err != nil || !bytes.Equal(readImage(t, active), adminBytes) {
		t.Fatalf("admin changes were not preserved: %v", err)
	}
	if _, err := manager.Prepare(t.Context(), guest, filepath.Join(t.TempDir(), "offline.qcow2")); err != nil || !bytes.Equal(readImage(t, active), guestBytes) {
		t.Fatalf("guest changes were not restored with source offline: %v", err)
	}
	if _, err := manager.Reset(t.Context(), admin); err == nil {
		t.Fatal("reset replaced an inactive selection")
	}
	reset, err := manager.Reset(t.Context(), guest)
	if err != nil || reset.RecoveryPath == "" {
		t.Fatalf("reset: %+v, %v", reset, err)
	}
	if !bytes.Equal(readImage(t, reset.RecoveryPath), guestBytes) || bytes.Equal(readImage(t, active), guestBytes) {
		t.Fatal("reset did not retain the old child and activate a fresh one")
	}
	if err := vhdx.VerifyChild(first.BasePath, active); err != nil {
		t.Fatal(err)
	}
	assertSiblingLocator(t, active, guest)
	assertSiblingLocator(t, reset.RecoveryPath, guest)
	if got := string(readImage(t, personal)); got != "untouched" {
		t.Fatalf("UserData changed: %q", got)
	}
}

func assertSiblingLocator(t *testing.T, name string, selection Selection) {
	t.Helper()
	child, err := vhdx.Inspect(name)
	if err != nil {
		t.Fatal(err)
	}
	want := `.\base-` + selection.BaseKey() + `.vhdx`
	if child.Parent == nil || len(child.Parent.Entries) != 2 || child.Parent.Entries[vhdx.ParentKeyRelativePath] != want {
		t.Fatalf("child %q does not have the exact sibling locator %q: %+v", name, want, child.Parent)
	}
}

func TestLegacyLayoutRequiresOfflineMigrationWithoutChangingActive(t *testing.T) {
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	selection := Selection{SystemID: "lab", Version: "previous", Role: "guest"}
	baseDir := filepath.Join(manager.Root, "Bases", selection.BaseKey())
	bootDir := filepath.Join(manager.Root, "Boot")
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	source := fixedFixture(t)
	baseBytes := readImage(t, source)
	legacyBase := filepath.Join(baseDir, "base.vhdx")
	if err := os.WriteFile(legacyBase, baseBytes, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CurrentSelection(t.Context()); !errors.Is(err, ErrLegacyLayout) || !strings.Contains(err.Error(), "offline migration") {
		t.Errorf("unmarked legacy base accepted: %v", err)
	}
	if err := os.Mkdir(bootDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, ".nativevhd.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "base.json"), []byte(fmt.Sprintf(`{"schema":1,"system_id":"lab","version":"previous","sha256":"%x","bytes":%d,"virtual_size":%d,"data_write_guid":"%s"}`, sha256.Sum256(baseBytes), info.FileSize, info.VirtualDiskSize, info.DataWriteGUID)), 0o600); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(bootDir, "active.vhdx")
	if err := vhdx.Create(active, vhdx.CreateOptions{
		VirtualDiskSize: info.VirtualDiskSize, LogicalSectorSize: info.LogicalSectorSize, PhysicalSectorSize: info.PhysicalSectorSize,
		Parent: &vhdx.ParentSpec{DataWriteGUID: info.DataWriteGUID, RelativePath: `..\Bases\` + selection.BaseKey() + `\base.vhdx`},
	}); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(bootDir, ".selection.json")
	oldManifest := []byte(`{"schema":1,"selection":{"system_id":"lab","version":"previous","role":"guest"}}`)
	if err := os.WriteFile(current, oldManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	oldActive := readImage(t, active)
	newSelection := selection
	newSelection.Version = "replacement"
	checks := []struct {
		name string
		run  func() error
	}{
		{"current", func() error { _, err := manager.CurrentSelection(t.Context()); return err }},
		{"status", func() error { _, err := manager.Status(t.Context(), selection); return err }},
		{"verify", func() error { _, err := manager.Verify(t.Context(), selection); return err }},
		{"budget", func() error { _, err := manager.Budget(t.Context()); return err }},
		{"prepare new version", func() error { _, err := manager.Prepare(t.Context(), newSelection, source); return err }},
		{"select", func() error { _, err := manager.Select(t.Context(), selection); return err }},
		{"reset", func() error { _, err := manager.Reset(t.Context(), selection); return err }},
		{"recover", func() error { _, err := manager.Recover(t.Context()); return err }},
	}
	for _, check := range checks {
		if err := check.run(); !errors.Is(err, ErrLegacyLayout) || !strings.Contains(err.Error(), "offline migration") {
			t.Errorf("%s did not reject legacy layout: %v", check.name, err)
		}
	}
	if !bytes.Equal(readImage(t, active), oldActive) || !bytes.Equal(readImage(t, current), oldManifest) || !bytes.Equal(readImage(t, legacyBase), baseBytes) {
		t.Fatal("existing legacy data or manifest changed")
	}
	if entries, err := os.ReadDir(bootDir); err != nil || len(entries) != 3 {
		t.Fatalf("legacy Boot directory was modified: %v, %v", entries, err)
	}
}

func TestParentIsNeverAcceptedThroughAHardLink(t *testing.T) {
	manager, selection, state := preparedFixture(t)
	alias := filepath.Join(filepath.Dir(state.BasePath), "parent-alias.vhdx")
	if err := os.Link(state.BasePath, alias); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(alias)
	old := readImage(t, state.ActivePath)
	if _, err := manager.Verify(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Fatalf("verified multiply-linked parent: %v", err)
	}
	if _, err := manager.Reset(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Fatalf("reset with multiply-linked parent: %v", err)
	}
	if !bytes.Equal(readImage(t, state.ActivePath), old) {
		t.Fatal("rejection changed active.vhdx")
	}
}

func writeWorkingPayload(t *testing.T, name string, marker []byte) {
	t.Helper()
	info, err := vhdx.Inspect(name)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, info.BlockSize)
	copy(payload, marker)
	offset := uint64(info.FileSize)
	writeImageAt(t, name, int64(offset), payload)
	writeImageAt(t, name, int64(info.BATOffset), binary.LittleEndian.AppendUint64(nil, offset|vhdx.PayloadBlockFullyPresent))
}

func TestStatusDoesNotInitializeAndCanceledPrepareDoesNotWrite(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	if status, err := manager.Status(t.Context(), Selection{}); err != nil || status.Active || status.Cached {
		t.Fatalf("fresh status: %+v, %v", status, err)
	}
	if budget, err := manager.Budget(t.Context()); err != nil || budget.ReserveBytes != DefaultReserveBytes || budget.ActiveGrowthBytes != 0 {
		t.Fatalf("fresh budget: %+v, %v", budget, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.Prepare(ctx, Selection{SystemID: "lab", Version: "v1", Role: "guest"}, fixedFixture(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("prepare canceled: %v", err)
	}
	if entries, err := os.ReadDir(manager.Root); err != nil || len(entries) != 0 {
		t.Fatalf("manager wrote into the fresh workspace: %v, %v", entries, err)
	}
}

func TestRejectsNonfixedInputAndTamperedBase(t *testing.T) {
	t.Run("dynamic", func(t *testing.T) {
		manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
		source := filepath.Join(t.TempDir(), "dynamic.vhdx")
		if err := vhdx.Create(source, vhdx.CreateOptions{VirtualDiskSize: 2 * vhdx.MiB, BlockSize: vhdx.MiB}); err != nil {
			t.Fatal(err)
		}
		info, err := vhdx.Inspect(source)
		if err != nil || !info.IsDynamicBase() {
			t.Fatalf("fixture is not a dynamic base: %+v, %v", info, err)
		}
		writeImageAt(t, source, int64(info.BATOffset)+8, binary.LittleEndian.AppendUint64(nil, vhdx.PayloadBlockZero))
		selection := Selection{SystemID: "lab", Version: "v1", Role: "guest"}
		status, err := manager.Prepare(t.Context(), selection, source)
		if err != nil || !status.Active || !status.Verified {
			t.Fatalf("sparse dynamic base rejected: %+v, %v", status, err)
		}
		if base, err := vhdx.Inspect(status.BasePath); err != nil || !base.IsDynamicBase() {
			t.Fatalf("installed base lost its dynamic layout: %+v, %v", base, err)
		}
		for _, state := range []uint64{vhdx.PayloadBlockUndefined, vhdx.PayloadBlockUnmapped, vhdx.PayloadBlockPartiallyPresent} {
			other := Manager{Root: t.TempDir(), ReserveBytes: 1}
			writeImageAt(t, source, int64(info.BATOffset), binary.LittleEndian.AppendUint64(nil, state))
			if _, err := other.Prepare(t.Context(), selection, source); err == nil {
				t.Fatalf("accepted a dynamic base with indeterminate block state %d", state)
			}
		}
	})
	t.Run("base payload", func(t *testing.T) {
		manager, selection, first := preparedFixture(t)
		if err := os.Chmod(first.BasePath, 0o600); err != nil {
			t.Fatal(err)
		}
		writeImageAt(t, first.BasePath, 4*vhdx.MiB, []byte("altered payload"))
		if current, err := manager.CurrentSelection(t.Context()); err != nil || current == nil || *current != selection {
			t.Fatalf("selection-only lookup: %+v, %v", current, err)
		}
		if status, err := manager.Status(t.Context(), selection); err != nil || !status.Prepared || status.Verified {
			t.Fatalf("fast status scanned the base payload or claimed verification: %+v, %v", status, err)
		}
		if _, err := manager.Budget(t.Context()); err != nil {
			t.Fatalf("budget scanned the base payload: %v", err)
		}
		if _, err := manager.Verify(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "digest") {
			t.Fatalf("verify did not reject base digest change: %v", err)
		}
		if _, err := manager.Reset(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "digest") {
			t.Fatalf("reset did not reject base digest change: %v", err)
		}
	})
}

func TestCurrentSelectionReadsOnlyBoundedManifest(t *testing.T) {
	manager, selection, first := preparedFixture(t)
	if verified, err := manager.Verify(t.Context(), selection); err != nil || !verified.Verified {
		t.Fatalf("verify active selection: %+v, %v", verified, err)
	}
	if err := os.Chmod(first.BasePath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(first.BasePath); err != nil {
		t.Fatal(err)
	}
	if got, err := manager.CurrentSelection(t.Context()); err != nil || got == nil || *got != selection {
		t.Fatalf("manifest lookup with no base: %+v, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(manager.Root, bootDir, currentName), bytes.Repeat([]byte{' '}, maxJSON+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CurrentSelection(t.Context()); err == nil {
		t.Fatal("accepted oversized current manifest")
	}
}

func TestRejectsDirtyOrMislinkedActiveChild(t *testing.T) {
	t.Run("dirty log", func(t *testing.T) {
		manager, selection, first := preparedFixture(t)
		const offset = 128 * vhdx.KiB
		header := readImage(t, first.ActivePath)[offset : offset+4*vhdx.KiB]
		header[48] = 1
		binary.LittleEndian.PutUint32(header[4:], 0)
		binary.LittleEndian.PutUint32(header[4:], crc32.Checksum(header, crc32.MakeTable(crc32.Castagnoli)))
		writeImageAt(t, first.ActivePath, offset, header)
		if _, err := manager.Status(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "log") {
			t.Fatalf("status did not reject pending child log: %v", err)
		}
	})
	t.Run("different locator, same GUID", func(t *testing.T) {
		manager, selection, first := preparedFixture(t)
		base, err := vhdx.Inspect(first.BasePath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(first.ActivePath); err != nil {
			t.Fatal(err)
		}
		if err := vhdx.Create(first.ActivePath, vhdx.CreateOptions{
			VirtualDiskSize: base.VirtualDiskSize, LogicalSectorSize: base.LogicalSectorSize, PhysicalSectorSize: base.PhysicalSectorSize,
			Parent: &vhdx.ParentSpec{DataWriteGUID: base.DataWriteGUID, RelativePath: `..\UserData\not-the-base.vhdx`},
		}); err != nil {
			t.Fatal(err)
		}
		if err := vhdx.VerifyChild(first.BasePath, first.ActivePath); err != nil {
			t.Fatalf("fixture does not isolate locator validation: %v", err)
		}
		if _, err := manager.Select(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "locator") {
			t.Fatalf("select did not reject the alternate locator: %v", err)
		}
	})
}

func TestVerifyRejectsAllocatedChildBlockOverlappingMetadata(t *testing.T) {
	manager, selection, first := preparedFixture(t)
	child, err := vhdx.Inspect(first.ActivePath)
	if err != nil {
		t.Fatal(err)
	}
	writeImageAt(t, first.ActivePath, int64(child.BATOffset), binary.LittleEndian.AppendUint64(nil, child.MetadataOffset|vhdx.PayloadBlockFullyPresent))
	if _, err := manager.Verify(t.Context(), selection); err == nil || !strings.Contains(err.Error(), "allocation") {
		t.Fatalf("verified child whose payload overlaps metadata: %v", err)
	}
}

func TestManagedBootDirectoryRejectsSymlinkAndForeignActive(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(manager.Root, bootDir)); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		if _, err := manager.Prepare(t.Context(), Selection{SystemID: "lab", Version: "v1", Role: "guest"}, fixedFixture(t)); err == nil {
			t.Fatal("symlinked Boot directory was accepted")
		}
		if contents, err := os.ReadDir(outside); err != nil || len(contents) != 0 {
			t.Fatalf("wrote outside the workspace: %v, %v", contents, err)
		}
	})
	t.Run("unmanaged active", func(t *testing.T) {
		manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
		boot := filepath.Join(manager.Root, bootDir)
		if err := os.Mkdir(boot, 0o700); err != nil {
			t.Fatal(err)
		}
		want := []byte("unmanaged existing data")
		active := filepath.Join(boot, activeName)
		if err := os.WriteFile(active, want, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Prepare(t.Context(), Selection{SystemID: "lab", Version: "v1", Role: "guest"}, fixedFixture(t)); err == nil {
			t.Fatal("unmanaged active slot was accepted")
		}
		if !bytes.Equal(readImage(t, active), want) {
			t.Fatal("unmanaged active slot was overwritten")
		}
		if _, err := os.Stat(filepath.Join(boot, lockName)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("initialized an unmanaged directory: %v", err)
		}
	})
}

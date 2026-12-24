package factorynative

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestWindowsModeSurvivesReturnAndIsolatesInstances(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id, other := enrolledWindowsInstance(t, catalog), enrolledWindowsInstance(t, catalog)
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "persist", verify); err != nil {
		t.Fatal(err)
	}
	if _, err := checkFastbootPool(t.Context(), catalog, id, 20<<30, verify); err == nil {
		t.Fatal("persistent mode advertised as eligible for restore-only fastboot")
	}
	for range 2 {
		if _, err := prepareInstanceBoot(t.Context(), catalog, id, "restore", verify, nil, nil); err == nil {
			t.Fatal("stale restore request accepted for persistent instance")
		}
		if _, err := prepareInstanceBoot(t.Context(), catalog, id, "persist", verify, nil, nil); err != nil {
			t.Fatal(err)
		}
		if done, err := reconcileWindowsReturn(t.Context(), catalog, id); err != nil || !done {
			t.Fatal(done, err)
		}
		view, err := (systemcatalog.Catalog{Dir: catalog.Dir}).Inventory()
		if err != nil || len(view.Systems) != 2 {
			t.Fatal(view, err)
		}
		for _, row := range view.Systems {
			if row.WindowsMode() != map[string]string{id: "persist", other: "restore"}[row.InstanceID] {
				t.Fatal("mode not scoped to instance", row)
			}
		}
	}
	if err := selectWindowsSlot(t.Context(), catalog, id, "V1", verify); err == nil {
		t.Fatal("switched parent while persistent mode was active")
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "restore", verify); err != nil {
		t.Fatal(err)
	}
	if err := selectWindowsSlot(t.Context(), catalog, id, "V1", verify); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsSignedBootSurvivesMissingSidecar(t *testing.T) {
	for _, mode := range []string{"restore", "persist"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
			id := enrolledWindowsInstance(t, catalog)
			verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
				return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
			}
			if err := selectWindowsMode(t.Context(), catalog, id, mode, verify); err != nil {
				t.Fatal(err)
			}
			record, err := prepareInstanceBoot(t.Context(), catalog, id, mode, verify, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := clearPendingWindowsBoot(catalog.Dir); err != nil {
				t.Fatal(err)
			}
			reopened := systemcatalog.Catalog{Dir: catalog.Dir, BackingDir: catalog.BackingDir}
			if done, err := reconcileWindowsReturn(t.Context(), reopened, "another"); err != nil || done {
				t.Fatal("wrong instance consumed boot", done, err)
			}
			record.FirmwareEntry = "Boot0008"
			if err := writePendingWindowsBoot(catalog.Dir, record); err != nil {
				t.Fatal(err)
			}
			if done, err := reconcileWindowsReturn(t.Context(), reopened, id); err == nil || done {
				t.Fatal("conflicting legacy receipt accepted", done, err)
			}
			if err := clearPendingWindowsBoot(catalog.Dir); err != nil {
				t.Fatal(err)
			}
			if done, err := reconcileWindowsReturn(t.Context(), reopened, id); err != nil || !done {
				t.Fatal("signed receipt missing after restart", done, err)
			}
			if done, err := reconcileWindowsReturn(t.Context(), reopened, id); err != nil || done {
				t.Fatal("consumed signed receipt twice", done, err)
			}
			if row, err := reopened.Inspect(id); err != nil || row.Busy || row.WindowsMode() != mode {
				t.Fatal("wrong state after return", row, err)
			}
		})
	}
}

func TestWindowsSignedSlotRecovery(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	for _, target := range []string{"V1", "V0"} {
		before, err := catalog.Inspect(id)
		if err != nil {
			t.Fatal(err)
		}
		token, err := catalog.BeginWindowsBoot(t.Context(), id, target, verify)
		if err != nil {
			t.Fatal(err)
		}
		reopened := systemcatalog.Catalog{Dir: catalog.Dir, BackingDir: catalog.BackingDir}
		pending, err := reopened.PendingWindowsBoot()
		if err != nil || pending == nil || pending.Token != token || pending.TargetSlot != target || pending.Mode != "restore" || pending.InstanceID != id {
			t.Fatal("lost signed slot intent", err)
		}
		if target == "V0" {
			record := PendingWindowsInstanceBoot{InstanceID: id, Token: token, TargetSlot: target, Mode: "restore", FirmwareEntry: pending.FirmwareEntry}
			if err := resetVerifiedWindowsLeaf(t.Context(), reopened, record, before.DefaultSlot, target); err != nil {
				t.Fatal(err)
			}
		}
		if done, err := reconcileWindowsReturn(t.Context(), reopened, id); !done || err != nil {
			t.Fatal("slot recovery failed", done, err)
		}
		if row, err := reopened.Inspect(id); err != nil || row.Busy || row.DefaultSlot != target || row.V1Revision != before.V1Revision || row.V0SHA256 != before.V0SHA256 {
			t.Fatal("wrong slot after return", row, err)
		}
		if pending, err := reopened.PendingWindowsBoot(); pending != nil || err != nil {
			t.Fatal("receipt retained after slot commit", err)
		}
	}
}

func TestReadyBootDoesNotCommitBeforeSelection(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	stop := errors.New("cancelled")
	checks := 0
	entryChanged := false
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		checks++
		if entryChanged {
			return "Boot0008", nil
		}
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	for _, scenario := range []string{"space", "cancel", "changed", "firmware", "persist", "expired", "success"} {
		checks = 0
		entryChanged = false
		free := uint64(20 << 30)
		mode := "restore"
		if scenario == "persist" {
			mode = "persist"
		}
		if scenario == "space" {
			free = 1
		}
		ctx, cancel := context.WithCancel(t.Context())
		selected := false
		record, err := prepareInstanceBoot(ctx, catalog, id, mode, verify, func() (uint64, error) { return free, nil }, func() error {
			selected = true
			if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil || checks != 1 {
				t.Fatal("early activation", pending, err, checks)
			}
			if _, err := catalog.Inventory(); !errors.Is(err, systemcatalog.ErrBusy) {
				t.Fatal("exclusive lock lost", err)
			}
			if scenario == "cancel" {
				return stop
			}
			if scenario == "changed" {
				free = 1
			}
			if scenario == "expired" {
				cancel()
			}
			entryChanged = scenario == "firmware"
			return nil
		})
		cancel()
		if scenario == "success" {
			if err != nil || checks != 2 || record.InstanceID != id || record.FirmwareEntry != "Boot0007" || record.Token == "" {
				t.Fatal(record, err, checks)
			}
			continue
		}
		if err == nil || selected != (scenario != "space" && scenario != "persist") || scenario == "cancel" && !errors.Is(err, stop) {
			t.Fatal(scenario, selected, err)
		}
		if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
			t.Fatal("rejected selection left pending boot", pending, err)
		}
	}
}

func TestReadyBootSupportsPersistentSelection(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "persist", verify); err != nil {
		t.Fatal(err)
	}
	selected := false
	record, err := prepareInstanceBoot(t.Context(), catalog, id, "persist", verify, func() (uint64, error) { return 20 << 30, nil }, func() error {
		selected = true
		return nil
	})
	if err != nil || !selected || record.Mode != "persist" || record.InstanceID != id || record.FirmwareEntry != "Boot0007" {
		t.Fatal(record, err, selected)
	}
}

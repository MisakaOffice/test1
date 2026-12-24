package systemcatalog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectOneInstanceDoesNotTrustSiblingOrEnableBoot(t *testing.T) {
	catalog, directory := testCatalog(t)
	first := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	second := enrollInstance(t, catalog, map[Role]string{RoleV0: "base", RoleActive: "child", RoleBootConfig: "bcd"})
	if err := os.Remove(filepath.Join(directory, instanceDir(first), "v0.img")); err != nil {
		t.Fatal(err)
	}
	view, err := catalog.Inventory()
	if err != nil || len(view.Systems) != 2 {
		t.Fatal(view, err)
	}
	for _, row := range view.Systems {
		want := map[string]string{first: "assets-missing", second: "deployment-needed"}[row.InstanceID]
		if row.BootState != want || row.Bootable || len(row.Artifacts) != 0 {
			t.Fatalf("unexpected signed inventory state: %+v", row)
		}
	}
	for id, want := range map[string]string{first: "backing-invalid", second: "handoff-unverified"} {
		row, err := catalog.Inspect(id)
		if err != nil || row.InstanceID != id || row.BootState != want || row.Bootable || row.CanDelete != (id == second) {
			t.Fatalf("inspect %s: %+v, %v", id, row, err)
		}
	}
	if _, err := catalog.BeginActivity(second, ActivityTransfer); err != nil {
		t.Fatal(err)
	}
	row, err := catalog.Inspect(second)
	if err != nil || row.BootState != "busy" || row.Activity != ActivityTransfer || row.CanDelete {
		t.Fatalf("busy: %+v, %v", row, err)
	}
	for _, id := range []string{"../", "ffffffffffffffffffffffffffffffff"} {
		if _, err := catalog.Inspect(id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unregistered ID: %v", err)
		}
	}
}

func TestInspectCannotRecoverPendingOrOpenWrongPool(t *testing.T) {
	catalog := separateCatalog(t)
	id, _, _ := pendingPoolDelete(t, catalog, true)
	if _, err := catalog.Inspect(id); !errors.Is(err, ErrBusy) {
		t.Fatalf("pending instance: %v", err)
	}
	wrongPool := catalog
	wrongPool.BackingDir += "-offline"
	if _, err := wrongPool.Inspect(id); !errors.Is(err, ErrOwnership) {
		t.Fatalf("wrong pool: %v", err)
	}
	view, err := catalog.Inventory()
	if err != nil || view.PendingOperation == nil || view.PendingOperation.InstanceID != id || len(view.Systems) != 0 {
		t.Fatalf("inspection changed the pending transaction: %+v, %v", view, err)
	}
}

package systemcatalog

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func TestSeparatePoolRenameRecoversEnrollment(t *testing.T) {
	for _, moved := range []bool{false, true} {
		phase := "intent"
		if moved {
			phase = "renamed"
		}
		t.Run(phase, func(t *testing.T) {
			catalog := separateCatalog(t)
			request := stageInstance(t, catalog, map[Role]string{RoleV0: "base", RoleBootConfig: "instance bcd"})
			id := request.StagingID
			if err := catalog.withStore(true, false, func(store *store, state *state) error {
				instance := Instance{InstanceID: id, Name: request.Name, OSType: request.OSType, Version: request.Version,
					LineageID: request.LineageID, Artifacts: request.Artifacts}
				for _, artifact := range request.Artifacts {
					if artifact.Role == RoleV0 {
						instance.V0SHA256 = artifact.SHA256
					}
				}
				stage := filepath.Join(store.poolDir, "incoming", id)
				if err := store.checkArtifacts(stage, instance, checkEnrollment); err != nil {
					return err
				}
				state.Pending = &transaction{Operation: Operation{Kind: "enroll", InstanceID: id}, StagingID: id, Instance: &instance}
				if err := store.save(state); err != nil || !moved {
					return err
				}
				return store.root.Rename(stage, store.instanceDir(id))
			}); err != nil {
				t.Fatal(err)
			}
			before := signedCatalogBytes(t, catalog)
			for _, read := range []func() (Snapshot, error){catalog.Inventory, catalog.List} {
				view, err := read()
				if err != nil || view.PendingOperation == nil || len(view.Systems) != 0 {
					t.Fatalf("read-only view recovered or advertised the pending import: %+v, %v", view, err)
				}
			}
			if !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
				t.Fatal("read-only view changed signed state")
			}
			if err := catalog.Rename(id, "Recovered"); err != nil {
				t.Fatal(err)
			}
			view, err := catalog.List()
			if err != nil || view.PendingOperation != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != id || view.Systems[0].Name != "Recovered" {
				t.Fatalf("rename did not recover import: %+v, %v", view, err)
			}
		})
	}
}

func TestSeparatePoolImportRecoversPartiallyUnlinkedDeletion(t *testing.T) {
	catalog := separateCatalog(t)
	target, _, trash := pendingPoolDelete(t, catalog, true)
	base := preparedArtifact(RoleV0, imagebundle.V0Filename, "base")
	manifest := imagebundle.Manifest{SystemID: "windows", V0: imagebundle.Member{SHA256: base.SHA256}}
	instance, err := catalog.importWindowsBundle(context.Background(), manifest, "New", nil, writeTestBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(trash); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quarantine remains after import: %v", err)
	}
	view, err := catalog.List()
	if err != nil || view.PendingOperation != nil || view.DefaultInstanceID == target || len(view.Systems) != 1 || view.Systems[0].InstanceID != instance.InstanceID {
		t.Fatalf("import did not recover deletion: %+v, %v", view, err)
	}
}

func TestSeparatePoolDeleteRecoversPendingDeletion(t *testing.T) {
	for _, sameTarget := range []bool{false, true} {
		catalog := separateCatalog(t)
		other := enrollInstance(t, catalog, map[Role]string{RoleV0: "other image"})
		pending, _, _ := pendingPoolDelete(t, catalog, false)
		target, count := other, 0
		if sameTarget {
			target, count = pending, 1
		}
		if err := catalog.Delete(target); err != nil {
			t.Fatalf("delete after pending deletion (same target %t): %v", sameTarget, err)
		}
		view, err := catalog.List()
		if err != nil || view.PendingOperation != nil || len(view.Systems) != count || (sameTarget && view.Systems[0].InstanceID != other) {
			t.Fatalf("delete after pending deletion (same target %t): %+v, %v", sameTarget, view, err)
		}
	}
}

func TestSeparatePoolRecoveryRejectsUnverifiedBacking(t *testing.T) {
	catalog := separateCatalog(t)
	other := enrollInstance(t, catalog, map[Role]string{RoleV0: "other image"})
	pending, live, trash := pendingPoolDelete(t, catalog, false)
	before := signedCatalogBytes(t, catalog)
	tamper := catalog
	tamper.BackingDir += "-unverified"
	if err := tamper.Rename(other, "No"); !errors.Is(err, ErrOwnership) {
		t.Fatalf("wrong pool did not fail closed: %v", err)
	}
	if _, _, err := tamper.CreateStaging(); !errors.Is(err, ErrOwnership) {
		t.Fatalf("new staging did not reject the wrong pool: %v", err)
	}
	if _, err := os.Lstat(tamper.BackingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery created an unverified pool: %v", err)
	}
	base := filepath.Join(live, "v0.img")
	info, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(base, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Delete(other); !errors.Is(err, ErrOwnership) {
		t.Fatalf("changed pending backing did not block delete: %v", err)
	}
	view, err := catalog.Inventory()
	if err != nil || view.PendingOperation == nil || view.PendingOperation.InstanceID != pending || len(view.Systems) != 1 || view.Systems[0].InstanceID != other {
		t.Fatalf("unsafe recovery changed inventory: %+v, %v", view, err)
	}
	if !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
		t.Fatal("unsafe recovery changed signed state")
	}
	if _, err := os.Lstat(trash); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unverified backing reached quarantine: %v", err)
	}
}

func TestSeparatePoolRecoveryRequiresExclusiveLock(t *testing.T) {
	catalog := separateCatalog(t)
	id, _, _ := pendingPoolDelete(t, catalog, false)
	before := signedCatalogBytes(t, catalog)
	if err := catalog.withStore(false, false, func(_ *store, _ *state) error {
		if _, _, err := catalog.CreateStaging(); !errors.Is(err, ErrBusy) {
			t.Fatalf("recovery bypassed shared catalog lock: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
		t.Fatal("lock contention changed signed state")
	}
	if err := catalog.Delete(id); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitRecoveryDoesNotInitializePristineControl(t *testing.T) {
	catalog := separateCatalog(t)
	for _, exists := range []bool{false, true} {
		if exists {
			if err := os.Mkdir(catalog.Dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := catalog.Recover(); err != nil {
			t.Fatalf("no pending transaction (control exists %t): %v", exists, err)
		}
		for _, path := range []string{filepath.Join(catalog.Dir, lockFile), filepath.Join(catalog.Dir, stateFile), catalog.BackingDir} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery initialized storage: %v", err)
			}
		}
	}
}

func pendingPoolDelete(t *testing.T, catalog Catalog, partial bool) (id, live, trash string) {
	t.Helper()
	id = enrollInstance(t, catalog, map[Role]string{RoleV0: "image", RoleReceipt: "receipt"})
	if err := catalog.SetDefault(id); err != nil {
		t.Fatal(err)
	}
	if err := catalog.withStore(true, false, func(store *store, state *state) error {
		liveDir, trashDir := store.instanceDir(id), filepath.Join(store.poolDir, "trash", id)
		live, trash = filepath.Join(store.root.Name(), liveDir), filepath.Join(store.root.Name(), trashDir)
		state.Pending = &transaction{Operation: Operation{Kind: "delete", InstanceID: id}}
		if err := store.save(state); err != nil || !partial {
			return err
		}
		if err := store.root.Rename(liveDir, trashDir); err != nil {
			return err
		}
		state.Pending.Detached = true
		if err := store.save(state); err != nil {
			return err
		}
		return store.root.Remove(filepath.Join(trashDir, "receipt.img"))
	}); err != nil {
		t.Fatal(err)
	}
	return id, live, trash
}

func signedCatalogBytes(t *testing.T, catalog Catalog) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(catalog.Dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

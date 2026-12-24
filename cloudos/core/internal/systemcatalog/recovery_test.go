package systemcatalog

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDeletionRecovery(t *testing.T) {
	for _, phase := range []string{"intent", "quarantined", "partial-unlink", "directory-removed"} {
		t.Run(phase, func(t *testing.T) {
			catalog, directory := testCatalog(t)
			target := enrollInstance(t, catalog, map[Role]string{RoleV0: "image", RoleReceipt: "receipt"})
			other := enrollInstance(t, catalog, map[Role]string{RoleV0: "other image"})
			if err := catalog.SetDefault(target); err != nil {
				t.Fatal(err)
			}
			live := instanceDir(target)
			trash := filepath.Join("trash", target)
			err := catalog.withStore(true, false, func(store *store, state *state) error {
				state.Pending = &transaction{Operation: Operation{Kind: "delete", InstanceID: target}}
				if err := store.save(state); err != nil || phase == "intent" {
					return err
				}
				if err := store.root.Rename(live, trash); err != nil || phase == "quarantined" {
					return err
				}
				state.Pending.Detached = true
				if err := store.save(state); err != nil {
					return err
				}
				for _, artifact := range state.Instances[target].Artifacts {
					if err := store.root.Remove(filepath.Join(trash, artifact.Name)); err != nil || phase == "partial-unlink" {
						return err
					}
				}
				return store.root.Remove(trash)
			})
			if err != nil {
				t.Fatal(err)
			}
			reopened := Catalog{Dir: directory}
			view, err := reopened.List()
			if err != nil || view.PendingOperation == nil || view.PendingOperation.InstanceID != target || len(view.Systems) != 1 || view.DefaultInstanceID != "" {
				t.Fatalf("interrupted delete view = %+v, %v", view, err)
			}
			if !errors.Is(reopened.Delete(other), ErrBusy) || !errors.Is(reopened.Rename(other, "Unrelated"), ErrBusy) {
				t.Fatal("unrelated mutation advanced the interrupted deletion")
			}
			if err := reopened.Delete(target); err != nil {
				t.Fatal(err)
			}
			if err := reopened.Recover(); err != nil {
				t.Fatal(err)
			}
			view, err = reopened.List()
			if err != nil || view.PendingOperation != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != other || view.DefaultInstanceID != "" {
				t.Fatalf("recovered view = %+v, %v", view, err)
			}
			for _, path := range []string{live, trash} {
				if _, err := os.Stat(filepath.Join(directory, path)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("deleted backing remains at %s: %v", path, err)
				}
			}
			if content, err := os.ReadFile(filepath.Join(directory, instanceDir(other), "v0.img")); string(content) != "other image" || err != nil {
				t.Fatalf("unrelated backing changed: %q, %v", content, err)
			}
		})
	}
}

func TestEnrollmentRecoveryAfterBackingMoved(t *testing.T) {
	catalog, directory := testCatalog(t)
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "base"})
	id := newID()
	err := catalog.withStore(true, false, func(store *store, state *state) error {
		instance := Instance{InstanceID: id, Name: request.Name, OSType: request.OSType, Version: request.Version,
			LineageID: request.LineageID, V0SHA256: request.Artifacts[0].SHA256, Artifacts: request.Artifacts}
		stage := filepath.Join("incoming", request.StagingID)
		if err := store.checkArtifacts(stage, instance, checkEnrollment); err != nil {
			return err
		}
		state.Pending = &transaction{Operation: Operation{Kind: "enroll", InstanceID: id}, Instance: &instance, StagingID: request.StagingID}
		if err := store.save(state); err != nil {
			return err
		}
		return store.root.Rename(stage, instanceDir(id))
	})
	if err != nil {
		t.Fatal(err)
	}
	reopened := Catalog{Dir: directory}
	view, err := reopened.List()
	if err != nil || len(view.Systems) != 0 || view.PendingOperation == nil || view.PendingOperation.Kind != "enroll" {
		t.Fatalf("interrupted enrollment visible as installed: %+v, %v", view, err)
	}
	if err := reopened.Recover(); err != nil {
		t.Fatal(err)
	}
	view, err = reopened.List()
	if err != nil || view.PendingOperation != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != id || view.Systems[0].Bootable {
		t.Fatalf("recovered enrollment: %+v, %v", view, err)
	}
}

func TestChangedBackingBeforeRecoveryIsNotMoved(t *testing.T) {
	catalog, directory := testCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "image"})
	if err := catalog.withStore(true, false, func(store *store, state *state) error {
		state.Pending = &transaction{Operation: Operation{Kind: "delete", InstanceID: id}}
		return store.save(state)
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, instanceDir(id), "v0.img")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Recover(); !errors.Is(err, ErrOwnership) {
		t.Fatalf("recovery accepted changed contents: %v", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "other" {
		t.Fatalf("unverified backing was moved or changed: %q, %v", content, err)
	}
}

func TestCatalogRejectsTamperedState(t *testing.T) {
	catalog, directory := testCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	path := filepath.Join(directory, stateFile)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content = bytes.ReplaceAll(content, []byte("Classroom"), []byte("Tampered"))
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.List(); err == nil || catalog.Delete(id) == nil {
		t.Fatal("tampered state accepted")
	}
	if content, err := os.ReadFile(filepath.Join(directory, instanceDir(id), "v0.img")); err != nil || string(content) != "base" {
		t.Fatalf("backing changed with tampered state: %q, %v", content, err)
	}
}

func TestSharedBackingCannotBeEnrolledOrDeleted(t *testing.T) {
	catalog, directory := testCatalog(t)
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "base"})
	shared := filepath.Join(filepath.Dir(directory), "share.img")
	staged := filepath.Join(directory, "incoming", request.StagingID, "v0.img")
	if err := os.Link(staged, shared); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, err := catalog.Enroll(request); !errors.Is(err, ErrOwnership) {
		t.Fatalf("enrollment accepted shared backing: %v", err)
	}
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	instance, err := catalog.Enroll(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(directory, instanceDir(instance.InstanceID), "v0.img"), shared); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Delete(instance.InstanceID); !errors.Is(err, ErrOwnership) {
		t.Fatalf("deletion accepted shared backing: %v", err)
	}
}

func TestConcurrentCatalogMutationIsRejected(t *testing.T) {
	catalog, directory := testCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	if err := catalog.withStore(true, false, func(_ *store, _ *state) error {
		reopened := Catalog{Dir: directory}
		if !errors.Is(reopened.Delete(id), ErrBusy) {
			t.Fatal("separate catalog handle bypassed exclusive lock")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

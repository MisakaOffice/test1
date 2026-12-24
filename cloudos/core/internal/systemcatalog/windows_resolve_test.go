package systemcatalog

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestWindowsResolutionRecovery(t *testing.T) {
	for _, stop := range []string{"intent", "backup", "installed", "committed", "cleaned", "corrupt", "stranger"} {
		t.Run(stop, func(t *testing.T) {
			catalog := separateCatalog(t)
			request := stageInstance(t, catalog, map[Role]string{RoleV0: "base", RoleActive: "edits", RoleBootConfig: "bcd", RoleV1: "first"})
			request.DefaultSlot, request.V1Revision = "V1", 1
			instance, err := catalog.Enroll(request)
			if err != nil {
				t.Fatal(err)
			}
			id := instance.InstanceID
			err = catalog.withStore(true, false, func(store *store, state *state) error {
				instance.BootDeploymentReserved, instance.DefaultMode = true, "persist"
				state.Instances[id] = instance
				stageID := newID()
				stage := filepath.Join(store.poolDir, "incoming", stageID)
				if err := store.root.Mkdir(stage, 0700); err != nil {
					return err
				}
				for name, data := range map[string]string{"active.img": "blank", "v1.img": "second"} {
					if err := store.root.WriteFile(filepath.Join(stage, name), []byte(data), 0600); err != nil {
						return err
					}
				}
				next, err := store.sealWindowsStage(stage, instance, true)
				if err != nil {
					return err
				}
				state.Pending = &transaction{Operation: Operation{Kind: "win-save", InstanceID: id}, StagingID: stageID, Instance: &next}
				if err := store.save(state); err != nil || stop == "intent" {
					return err
				}
				for _, name := range []string{"v1.img", "active.img"} {
					live := filepath.Join(store.instanceDir(id), name)
					if err := store.root.Rename(live, filepath.Join(stage, "old-"+name)); err != nil || stop == "backup" {
						return err
					}
					if stop == "stranger" {
						return store.root.WriteFile(live, []byte("foreign"), 0600)
					}
					if stop == "corrupt" {
						return store.root.WriteFile(filepath.Join(stage, name), []byte("broken"), 0600)
					}
					if err := store.root.Rename(filepath.Join(stage, name), live); err != nil || stop == "installed" {
						return err
					}
				}
				state.Instances[id], state.Pending.Instance, state.Pending.Detached = next, &instance, true
				if err := store.save(state); err != nil || stop == "committed" {
					return err
				}
				return store.root.Remove(filepath.Join(stage, "old-active.img"))
			})
			if err != nil {
				t.Fatal(err)
			}
			err = catalog.RecoverPending(Operation{Kind: "win-save", InstanceID: id})
			if stop == "corrupt" || stop == "stranger" {
				if err == nil {
					t.Fatal("untrusted file accepted")
				}
				if _, err := catalog.Inspect(id); !errors.Is(err, ErrBusy) {
					t.Fatal("unfinished chain became visible", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := catalog.Recover(); err != nil {
				t.Fatal(err)
			}
			row, err := catalog.Inspect(id)
			if err != nil || row.V1Revision != 2 || row.WindowsMode() != "restore" || row.BootState != "handoff-unverified" {
				t.Fatal(row, err)
			}
		})
	}
}

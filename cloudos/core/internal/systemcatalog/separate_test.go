package systemcatalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func separateCatalog(t *testing.T) Catalog {
	t.Helper()
	parent := t.TempDir()
	return Catalog{Dir: filepath.Join(parent, "control"), BackingDir: filepath.Join(parent, "pool")}
}

func TestSharedSystemsIsolatesImportedWindows(t *testing.T) {
	catalog := separateCatalog(t)
	systems := filepath.Join(catalog.BackingDir, "CloudOS", "Systems")
	other := Catalog{Dir: catalog.Dir + "-other", BackingDir: catalog.BackingDir}
	foreign := enrollInstance(t, other, map[Role]string{RoleV0: "other pool"})
	for _, name := range []string{"Windows-factory", "Linux-" + foreign, "unknown"} {
		if err := os.MkdirAll(filepath.Join(systems, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(systems, name, "v0.img"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "import"})
	if _, err := catalog.enrollWithID(request, foreign, nil, nil); !errors.Is(err, ErrOwnership) {
		t.Fatalf("claimed another pool's instance: %v", err)
	}
	instance, err := catalog.Enroll(request)
	if err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(systems, "Windows-"+instance.InstanceID)
	if data, err := os.ReadFile(filepath.Join(live, "v0.img")); err != nil || string(data) != "import" {
		t.Fatal("wrong live location", err)
	}
	if err := catalog.Delete(instance.InstanceID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(live); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("selected instance remains", err)
	}
	for _, name := range []string{"Windows-factory", "Linux-" + foreign, "unknown", "Windows-" + foreign} {
		want := name
		if name == "Windows-"+foreign {
			want = "other pool"
		}
		if data, err := os.ReadFile(filepath.Join(systems, name, "v0.img")); err != nil || string(data) != want {
			t.Fatalf("unrelated system %q changed: %q %v", name, data, err)
		}
	}
}

func TestSharedSystemsRejectsRedirectedParents(t *testing.T) {
	for _, parent := range []string{"CloudOS", "CloudOS/Systems", "CloudOS/Control", "CloudOS/Control/WindowsPools"} {
		t.Run(parent, func(t *testing.T) {
			catalog := separateCatalog(t)
			link := filepath.Join(catalog.BackingDir, parent)
			if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			if err := os.Symlink(outside, link); err != nil {
				t.Skip(err)
			}
			if _, _, err := catalog.CreateStaging(); !errors.Is(err, ErrOwnership) {
				t.Fatalf("redirected parent accepted: %v", err)
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatalf("redirected parent modified: %v %v", entries, err)
			}
		})
	}
}

func TestSharedCacheChecksPrivateDirectoriesBeforeBinding(t *testing.T) {
	catalog := separateCatalog(t)
	denied := errors.New("unapproved NTFS ACL")
	catalog.CheckCacheDir = func(name string, dir *os.Root, fresh bool) error {
		if !fresh || dir.Name() != filepath.Join(catalog.BackingDir, name) {
			t.Fatalf("unexpected checked directory %q: %q %t", name, dir.Name(), fresh)
		}
		if name == "CloudOS/Control/WindowsPools" {
			return denied
		}
		return nil
	}
	if _, _, err := catalog.CreateStaging(); !errors.Is(err, denied) {
		t.Fatalf("unchecked binding: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(catalog.BackingDir, "CloudOS/Control/WindowsPools")); err != nil || len(entries) != 0 {
		t.Fatalf("published unprotected pool: %v %v", entries, err)
	}
}

func TestBoundPoolDoesNotRecreateSharedParents(t *testing.T) {
	for _, parent := range []string{"CloudOS/Systems", "CloudOS/Control/WindowsPools"} {
		catalog := separateCatalog(t)
		id := enrollInstance(t, catalog, map[Role]string{RoleV0: "untouched"})
		path := filepath.Join(catalog.BackingDir, parent)
		if err := os.Rename(path, path+"-offline"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := catalog.CreateStaging(); !errors.Is(err, ErrOwnership) {
			t.Fatalf("missing %s: %v", parent, err)
		}
		if err := catalog.Delete(id); !errors.Is(err, ErrOwnership) {
			t.Fatalf("deleted with missing %s: %v", parent, err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing %s recreated: %v", parent, err)
		}
	}
}

func TestPinnedCacheRootMustMatchPath(t *testing.T) {
	catalog := separateCatalog(t)
	if err := os.Mkdir(catalog.BackingDir, 0700); err != nil {
		t.Fatal(err)
	}
	handle, err := os.Open(catalog.BackingDir)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	catalog.BackingHandle = handle
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "image"})
	catalog.BackingDir = t.TempDir()
	if err := catalog.Delete(id); !errors.Is(err, ErrOwnership) {
		t.Fatalf("mismatched cache accepted: %v", err)
	}
	if entries, err := os.ReadDir(catalog.BackingDir); err != nil || len(entries) != 0 {
		t.Fatalf("wrong cache modified: %v %v", entries, err)
	}
}

func TestBoundPoolDoesNotRecreateMissingDirectories(t *testing.T) {
	for _, missing := range []string{"pool", "incoming"} {
		t.Run(missing, func(t *testing.T) {
			catalog := separateCatalog(t)
			_, stage, err := catalog.CreateStaging()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Dir(stage)
			if missing == "pool" {
				path = filepath.Dir(path)
			}
			if err := os.Rename(path, path+"-offline"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := catalog.CreateStaging(); !errors.Is(err, ErrOwnership) {
				t.Fatalf("missing %s was accepted: %v", missing, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing %s was recreated: %v", missing, err)
			}
		})
	}
}

func TestBoundPoolDoesNotClaimReplacement(t *testing.T) {
	catalog := separateCatalog(t)
	_, stage, err := catalog.CreateStaging()
	if err != nil {
		t.Fatal(err)
	}
	pool := filepath.Dir(filepath.Dir(stage))
	if err := os.Rename(pool, pool+"-offline"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"incoming", "instances", "trash"} {
		if err := os.MkdirAll(filepath.Join(pool, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := catalog.CreateStaging(); !errors.Is(err, ErrOwnership) {
		t.Fatalf("replacement pool was adopted: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(pool, "incoming"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("replacement pool was modified: %v, %v", entries, err)
	}
}

func TestFailedPoolPreparationDoesNotPublishBinding(t *testing.T) {
	catalog := separateCatalog(t)
	if err := os.WriteFile(catalog.BackingDir, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := catalog.CreateStaging(); err == nil {
		t.Fatal("file accepted as backing directory")
	}
	root, err := os.OpenRoot(catalog.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	state, err := (&store{root: root, control: root}).load(false)
	if err != nil || state.PoolID != "" {
		t.Fatalf("failed preparation left a binding: %v, %v", state, err)
	}
}

func TestBindingDoesNotReusePreexistingPoolDirectory(t *testing.T) {
	catalog := separateCatalog(t)
	unrelated := filepath.Join(catalog.BackingDir, strings.Repeat("a", 32))
	if err := os.MkdirAll(unrelated, 0700); err != nil {
		t.Fatal(err)
	}
	_, stage, err := catalog.CreateStaging()
	if err != nil || filepath.Dir(filepath.Dir(stage)) == unrelated {
		t.Fatalf("did not create a separate pool: %q, %v", stage, err)
	}
	entries, err := os.ReadDir(unrelated)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unrelated directory was touched: %v, %v", entries, err)
	}
}

func TestInventoryReadsOnlyControlAndSkipsPendingTarget(t *testing.T) {
	catalog := separateCatalog(t)
	view, err := catalog.Inventory()
	if err != nil || view.Systems == nil || len(view.Systems) != 0 {
		t.Fatalf("empty inventory: %+v, %v", view, err)
	}
	for _, path := range []string{catalog.Dir, catalog.BackingDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("inventory initialized storage: %v", err)
		}
	}
	if err := os.Mkdir(catalog.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if view, err := catalog.Inventory(); err != nil || view.Systems == nil || len(view.Systems) != 0 {
		t.Fatalf("pristine control inventory: %+v, %v", view, err)
	}
	visible := enrollInstance(t, catalog, map[Role]string{RoleV0: "visible"})
	pending := enrollInstance(t, catalog, map[Role]string{RoleV0: "pending"})
	if err := catalog.SetDefault(pending); err != nil {
		t.Fatal(err)
	}
	if err := catalog.withStore(true, false, func(store *store, state *state) error {
		state.Pending = &transaction{Operation: Operation{Kind: "delete", InstanceID: pending}}
		return store.save(state)
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(catalog.BackingDir, catalog.BackingDir+"-offline"); err != nil {
		t.Fatal(err)
	}
	view, err = catalog.Inventory()
	if err != nil || view.DefaultInstanceID != "" || len(view.Systems) != 1 || view.PendingOperation == nil || view.PendingOperation.InstanceID != pending {
		t.Fatalf("inventory with unavailable pool: %+v, %v", view, err)
	}
	if system := view.Systems[0]; system.InstanceID != visible || system.Bootable || system.CanDelete || len(system.Artifacts) != 0 {
		t.Fatalf("unexpected inventory row: %+v", system)
	}
	if _, err := (Catalog{Dir: catalog.Dir}).Inventory(); err != nil {
		t.Fatalf("inventory required a backing path: %v", err)
	}
	if err := os.WriteFile(filepath.Join(catalog.Dir, stateFile), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if view, err := catalog.Inventory(); err == nil || len(view.Systems) != 0 || strings.Contains(err.Error(), catalog.Dir) {
		t.Fatalf("invalid signed inventory accepted or exposed a path: %+v, %v", view, err)
	}
}

func TestFailedBundleExtractionRemovesOnlyItsUncommittedStage(t *testing.T) {
	catalog := separateCatalog(t)
	_, sibling, err := catalog.CreateStaging()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ImportWindowsBundle(context.Background(), imagebundle.Source{}, imagebundle.Manifest{
		SystemID: "system", V0: imagebundle.Member{SHA256: strings.Repeat("a", 64)},
	}, "demo"); err == nil {
		t.Fatal("accepted invalid image source")
	}
	entries, err := os.ReadDir(filepath.Dir(sibling))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(sibling) {
		t.Fatalf("cleanup left its own stage or touched sibling: %v, %v", entries, err)
	}
}

func TestBundleCleanupPreservesStageReferencedBySignedIntent(t *testing.T) {
	catalog := separateCatalog(t)
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "staged"})
	var identity os.FileInfo
	created := make(map[string]os.FileInfo)
	if err := catalog.withStore(true, false, func(store *store, state *state) error {
		var err error
		stage := filepath.Join(store.poolDir, "incoming", request.StagingID)
		identity, err = store.root.Lstat(stage)
		if err != nil {
			return err
		}
		artifact := request.Artifacts[0]
		created[artifact.Name], err = store.root.Lstat(filepath.Join(stage, artifact.Name))
		if err != nil {
			return err
		}
		instance := Instance{InstanceID: newID(), Name: request.Name, OSType: request.OSType, Version: request.Version,
			LineageID: request.LineageID, V0SHA256: artifact.SHA256, Artifacts: request.Artifacts}
		if err := store.checkArtifacts(stage, instance, checkEnrollment); err != nil {
			return err
		}
		state.Pending = &transaction{Operation: Operation{Kind: "enroll", InstanceID: instance.InstanceID},
			StagingID: request.StagingID, Instance: &instance}
		return store.save(state)
	}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.discardBundleStage(request.StagingID, identity, created); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Recover(); err != nil {
		t.Fatalf("cleanup broke enrollment recovery: %v", err)
	}
	if view, err := catalog.List(); err != nil || len(view.Systems) != 1 || view.PendingOperation != nil {
		t.Fatalf("enrollment was not recovered: %+v, %v", view, err)
	}
}

func TestBundleCleanupRejectsUnexpectedStageContents(t *testing.T) {
	catalog := separateCatalog(t)
	id, stage, identity, err := catalog.createStaging()
	if err != nil {
		t.Fatal(err)
	}
	created := make(map[string]os.FileInfo)
	for _, name := range []string{"base.vhdx", "unrelated"} {
		path := filepath.Join(stage, name)
		if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
		if name == "base.vhdx" {
			created[name], err = os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := catalog.discardBundleStage(id, identity, created); !errors.Is(err, ErrOwnership) {
		t.Fatalf("unexpected stage inventory was accepted: %v", err)
	}
	if entries, err := os.ReadDir(stage); err != nil || len(entries) != 2 {
		t.Fatalf("unverified stage was modified: %v, %v", entries, err)
	}
}

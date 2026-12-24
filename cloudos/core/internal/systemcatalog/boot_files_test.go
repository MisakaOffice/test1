package systemcatalog

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func rejectBootCallback(t *testing.T) func(string, Instance, map[Role]*os.File) error {
	t.Helper()
	return func(string, Instance, map[Role]*os.File) error {
		t.Fatal("unexpected boot callback")
		return nil
	}
}

func TestWithBootFilesSelectedHandles(t *testing.T) {
	catalog := separateCatalog(t)
	sibling := enrollInstance(t, catalog, map[Role]string{RoleV0: "other"})
	want := map[Role]string{RoleV0: "base", RoleV1: "revision", RoleActive: "working", RoleBootConfig: "bcd"}
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "base", RoleV1: "revision", RoleActive: "working", RoleBootConfig: "bcd", RoleReceipt: "receipt", RoleDraft: "draft"})
	request.V1Revision = 1
	selected, err := catalog.Enroll(request)
	if err != nil {
		t.Fatal(err)
	}
	pools, err := os.ReadDir(filepath.Join(catalog.BackingDir, "CloudOS/Control/WindowsPools"))
	if err != nil || len(pools) != 1 {
		t.Fatalf("registered pool: %v, %v", pools, err)
	}
	pool := pools[0].Name()
	if err := os.Remove(filepath.Join(catalog.BackingDir, "CloudOS/Systems", "Windows-"+sibling, "v0.img")); err != nil {
		t.Fatal(err)
	}
	callbackErr := errors.New("stop handoff")
	var borrowed []*os.File
	err = catalog.WithBootFiles(selected.InstanceID, func(poolID string, instance Instance, files map[Role]*os.File) error {
		if poolID != pool || instance.InstanceID != selected.InstanceID || len(files) != len(want) {
			t.Fatalf("unexpected handoff: %s %s %v", poolID, instance.InstanceID, files)
		}
		for role, content := range want {
			file := files[role]
			if file == nil {
				t.Fatalf("missing %s", role)
			}
			data, err := io.ReadAll(file)
			if err != nil || string(data) != content {
				t.Fatalf("%s: got %q, %v", role, data, err)
			}
			if _, err := file.WriteAt([]byte("x"), 0); err == nil {
				t.Fatalf("%s is writable", role)
			}
			borrowed = append(borrowed, file)
			delete(files, role)
		}
		if err := catalog.Rename(selected.InstanceID, "locked"); !errors.Is(err, ErrBusy) {
			t.Fatalf("control writer during callback: %v", err)
		}
		seal, err := os.Open(filepath.Join(catalog.BackingDir, "CloudOS/Control/WindowsPools", pool, poolSeal))
		if err != nil {
			t.Fatal(err)
		}
		defer seal.Close()
		if err := lockCatalog(seal, true); !errors.Is(err, ErrBusy) {
			t.Fatalf("pool writer during callback: %v", err)
		}
		if _, err := catalog.Inspect(selected.InstanceID); err != nil {
			t.Fatalf("shared reader during callback: %v", err)
		}
		return callbackErr
	})
	if err != callbackErr {
		t.Fatalf("callback error: %v", err)
	}
	for _, file := range borrowed {
		if file.Fd() != ^uintptr(0) {
			t.Fatal("borrowed handle still open")
		}
	}
	if err := catalog.Rename(selected.InstanceID, "available"); err != nil {
		t.Fatalf("writer after callback: %v", err)
	}
}

func TestWithBootFilesGuards(t *testing.T) {
	catalog := separateCatalog(t)
	reject := rejectBootCallback(t)
	if err := catalog.WithBootFiles(newID(), reject); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty catalog: %v", err)
	}
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	for _, invalid := range []string{instanceDir(id), "Classroom", newID()} {
		if err := catalog.WithBootFiles(invalid, reject); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unregistered ID %q: %v", invalid, err)
		}
	}
	if err := catalog.WithBootFiles(id, nil); err == nil {
		t.Fatal("nil callback accepted")
	}
	local, _ := testCatalog(t)
	localID := enrollInstance(t, local, map[Role]string{RoleV0: "legacy"})
	if err := local.WithBootFiles(localID, reject); err == nil {
		t.Fatal("non-separate pool accepted")
	}
	wrong := catalog
	wrong.BackingDir = t.TempDir()
	if err := wrong.WithBootFiles(id, reject); !errors.Is(err, ErrOwnership) {
		t.Fatalf("unbound pool: %v", err)
	}
	token, err := catalog.BeginActivity(id, ActivityRunning)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.WithBootFiles(id, reject); !errors.Is(err, ErrBusy) {
		t.Fatalf("running: %v", err)
	}
	if err := catalog.EndActivity(id, token); err != nil {
		t.Fatal(err)
	}
	sibling := enrollInstance(t, catalog, map[Role]string{RoleV0: "other"})
	token, err = catalog.BeginActivity(sibling, ActivityTransfer)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.WithBootFiles(id, reject); !errors.Is(err, ErrBusy) {
		t.Fatalf("sibling activity: %v", err)
	}
	if err := catalog.EndActivity(sibling, token); err != nil {
		t.Fatal(err)
	}
	pendingPoolDelete(t, catalog, true)
	before := signedCatalogBytes(t, catalog)
	if err := catalog.WithBootFiles(id, reject); !errors.Is(err, ErrBusy) || !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
		t.Fatalf("sibling transaction was ignored or recovered: %v", err)
	}
}

func TestWithBootFilesRejectsChangedLayout(t *testing.T) {
	for _, change := range []string{"identity", "size", "mtime", "unregistered", "missing-receipt"} {
		t.Run(change, func(t *testing.T) {
			catalog := separateCatalog(t)
			id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base", RoleReceipt: "receipt"})
			err := catalog.withStore(false, false, func(store *store, state *state) error {
				dir := filepath.Join(store.root.Name(), store.instanceDir(id))
				path := filepath.Join(dir, "v0.img")
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				switch change {
				case "identity":
					if err := os.Rename(path, filepath.Join(catalog.BackingDir, "original")); err != nil {
						return err
					}
					if err := os.WriteFile(path, []byte("base"), 0600); err != nil {
						return err
					}
				case "size":
					if err := os.Truncate(path, 1); err != nil {
						return err
					}
				case "mtime":
					return os.Chtimes(path, info.ModTime(), info.ModTime().Add(time.Hour))
				case "unregistered":
					return os.WriteFile(filepath.Join(dir, "extra"), []byte("extra"), 0600)
				case "missing-receipt":
					return os.Remove(filepath.Join(dir, "receipt.img"))
				}
				return os.Chtimes(path, info.ModTime(), info.ModTime())
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := catalog.WithBootFiles(id, rejectBootCallback(t)); !errors.Is(err, ErrOwnership) {
				t.Fatalf("changed inventory accepted: %v", err)
			}
		})
	}
}

func TestWithBootFilesVerifiesLockedPoolAndControl(t *testing.T) {
	catalog := separateCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	var markerPath string
	err := catalog.WithBootFiles(id, func(poolID string, _ Instance, files map[Role]*os.File) error {
		if len(files) != 1 || files[RoleV0] == nil {
			t.Fatalf("unexpected handles for V0-only inventory: %v", files)
		}
		markerPath = filepath.Join(catalog.BackingDir, "CloudOS/Control/WindowsPools", poolID, poolSeal)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	marker, err := os.OpenFile(markerPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Close()
	if err := lockCatalog(marker, true); err != nil {
		t.Fatal(err)
	}
	reject := rejectBootCallback(t)
	if err := catalog.WithBootFiles(id, reject); !errors.Is(err, ErrBusy) {
		t.Fatalf("exclusive pool lock: %v", err)
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, []byte("invalid binding"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := catalog.WithBootFiles(id, reject); !errors.Is(err, ErrOwnership) {
		t.Fatalf("invalid pool seal: %v", err)
	}
	if err := os.WriteFile(markerPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalog.Dir, stateFile), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := catalog.WithBootFiles(id, reject); err == nil {
		t.Fatal("unsigned control state accepted")
	}
}

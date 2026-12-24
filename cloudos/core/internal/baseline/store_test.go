package baseline

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"testing"
)

func TestDiskStoreCrashBoundaries(t *testing.T) {
	fault := errors.New("simulated disk failure")
	for _, step := range []string{"file-sync", "rename", "dir-sync"} {
		for _, phase := range []string{"prepare", "commit"} {
			t.Run(phase+"/"+step, func(t *testing.T) {
				engine, disk := diskEngine(t)
				engine.systemID = "win10-ltsc"
				apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
				var tx Transaction
				evidence := Evidence{DraftFileID: "draft", RetiredFileID: "draft", Image: artifact("new-image"), Template: artifact("new-template")}
				if phase == "commit" {
					tx = prepare(t, engine, Publish)
				}
				switch step {
				case "file-sync":
					disk.syncFile = func(*os.File) error { return fault }
				case "rename":
					disk.replace = func(*os.Root, string, string) error { return fault }
				case "dir-sync":
					var replaced bool
					disk.syncDir = func(*os.Root) error {
						if replaced {
							return fault
						}
						return nil
					}
					disk.replace = func(root *os.Root, source, target string) error {
						if err := root.Rename(source, target); err != nil {
							return err
						}
						replaced = true
						return nil
					}
				}
				var err error
				if phase == "prepare" {
					tx, err = engine.Prepare(Publish)
					if tx != (Transaction{}) {
						t.Fatal("returned a usable intent despite persistence failure")
					}
				} else {
					err = engine.Commit(tx, evidence)
				}
				if !errors.Is(err, fault) {
					t.Fatalf("persistence failure not returned: %v", err)
				}
				if step == "dir-sync" {
					if _, err := engine.Load(); !errors.Is(err, fault) {
						t.Fatalf("trusted unconfirmed rename: %v", err)
					}
				}
				reopened := diskReopen(t, disk.root.Name(), engine.binding, engine.key)
				after := load(t, reopened)
				if phase == "commit" && step == "dir-sync" {
					if after.Latest != 1 || after.Draft != nil || after.Pending != nil || after.Versions[1].Image != evidence.Image {
						t.Fatalf("reopened after completed rename: %+v", after)
					}
					if head, ok := after.ReleaseHistory().Latest(); !ok || head.Revision != 1 {
						t.Fatalf("release and image pointer did not commit together: %+v", head)
					}
					if err := reopened.Commit(tx, evidence); !errors.Is(err, ErrStale) {
						t.Fatalf("committed replay not stale: %v", err)
					}
					return
				}
				if _, ok := after.ReleaseHistory().Latest(); ok {
					t.Fatal("release was visible before pointer commit")
				}
				if after.Latest != 0 || after.Draft == nil || after.Draft.FileID != "draft" {
					t.Fatalf("unsafe recovered state: %+v", after)
				}
				if phase == "prepare" && step != "dir-sync" {
					if after.Pending != nil {
						t.Fatal("failed prepare unexpectedly replaced catalog")
					}
					return
				}
				if after.Pending == nil || after.Pending.Plan.Action != Publish {
					t.Fatalf("lost recoverable intent: %+v", after)
				}
				if _, err := reopened.Prepare(Normal); !errors.Is(err, ErrPending) {
					t.Fatalf("pending publish allowed a competing boot: %v", err)
				}
				if phase == "commit" {
					if err := reopened.Commit(*after.Pending, evidence); err != nil || load(t, reopened).Latest != 1 {
						t.Fatalf("cannot commit reverified artifacts after reopen: %v", err)
					}
					if head, ok := load(t, reopened).ReleaseHistory().Latest(); !ok || head.Revision != 1 || head.LineageID != tx.ID {
						t.Fatalf("replayed intent produced the wrong release: %+v", head)
					}
				}
			})
		}
	}
}

func TestDiskStoreRejectsCatalogReplacementByDirectory(t *testing.T) {
	engine, disk := diskEngine(t)
	if err := disk.root.Remove(CatalogName); err != nil {
		t.Fatal(err)
	}
	if err := disk.root.Mkdir(CatalogName, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("directory accepted: %v", err)
	}
	if err := engine.Initialize(artifact("base"), artifact("blank"), "legacy"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("directory did not block initialization: %v", err)
	}
}

func diskEngine(t *testing.T) (*Engine, *diskStore) {
	t.Helper()
	engine := diskReopen(t, t.TempDir(), Binding{"installation", "seal"}, [32]byte{1})
	if err := engine.Initialize(artifact("base"), artifact("blank-0"), "legacy"); err != nil {
		t.Fatal(err)
	}
	return engine, engine.store.(*diskStore)
}

func diskReopen(t *testing.T, path string, binding Binding, key [32]byte) *Engine {
	t.Helper()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	disk := &diskStore{
		root: root,
		openRead: func(root *os.Root) (*os.File, error) {
			return root.Open(CatalogName)
		},
		trustedFile: func(info fs.FileInfo) bool { return info.Mode().IsRegular() },
		syncFile:    (*os.File).Sync,
		replace:     (*os.Root).Rename,
		syncDir:     testSyncDir,
	}
	return &Engine{store: disk, binding: binding, key: key}
}

func testSyncDir(root *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return syncDirectory(root)
}

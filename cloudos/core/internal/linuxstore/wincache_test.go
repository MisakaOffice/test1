package linuxstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func TestWinCacheSplitStorageLifecycle(t *testing.T) {
	p3Dir := t.TempDir()
	cacheDir := t.TempDir()

	p3Root, err := os.OpenRoot(p3Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p3Root.Close()
	cacheRoot, err := os.OpenRoot(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer cacheRoot.Close()

	baseTree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(baseTree, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseTree, "etc", "os-release"), []byte("ID=ubuntu\nVERSION_ID=24.04\n"), 0644); err != nil {
		t.Fatal(err)
	}
	rootTar := filepath.Join(t.TempDir(), "v0-root.tar")
	if err := PackTarRootTree(baseTree, rootTar); err != nil {
		t.Fatal(err)
	}
	rootBytes, err := os.ReadFile(rootTar)
	if err != nil {
		t.Fatal(err)
	}
	// Make root.ext4 much larger than p3Available to prove root.ext4 uses WINCACHE capacity!
	paddedRoot := append(rootBytes, bytes.Repeat([]byte("R"), 64<<10)...)
	// Keep valid tar by using rootBytes directly and giving P3 smaller budget than len(rootBytes)
	if len(rootBytes) < 1024 {
		t.Fatalf("unexpectedly small tar: %d", len(rootBytes))
	}
	_ = paddedRoot

	kernelBytes := []byte("KERNEL-V0-" + strings.Repeat("k", 64))
	initrdBytes := []byte("INITRD-V0-" + strings.Repeat("i", 64))
	var bundleBuf bytes.Buffer
	info, err := linuxbundle.Pack(t.Context(), &bundleBuf, linuxbundle.QCOW2, linuxbundle.Release{
		SystemID:  "ubuntu-desktop",
		LineageID: strings.Repeat("b", 32),
		Revision:  1,
	}, []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: int64(len(kernelBytes)), Reader: bytes.NewReader(kernelBytes)},
		{Slot: "V0", Kind: "initrd", Size: int64(len(initrdBytes)), Reader: bytes.NewReader(initrdBytes)},
		{Slot: "V0", Kind: "root.ext4", Size: int64(len(rootBytes)), Reader: bytes.NewReader(rootBytes)},
	})
	if err != nil {
		t.Fatal(err)
	}

	const p3Part = "45e16bcb-3333-4111-9a11-100000000001"
	const p3FS = "45e16bcb-3333-4111-9a11-100000000002"
	const cachePart = "45e16bcb-3333-4111-9a11-100000000004"

	prepareCalls := 0
	cache := &CachePool{
		Root:        cacheRoot,
		Dir:         cacheDir,
		PARTUUID:    cachePart,
		Available:   100 << 20,
		LayerDriver: DirWorkingLayer{},
		PrepareSlot: func(_ context.Context, _, initrdPath, _ string) error {
			prepareCalls++
			orig, err := os.ReadFile(initrdPath)
			if err != nil {
				return err
			}
			return os.WriteFile(initrdPath, append(orig, []byte("+NTFS3_OVERLAY")...), 0600)
		},
	}

	// P3 budget is only 512 bytes (smaller than root.ext4!), proving root.ext4 is charged to WINCACHE!
	p3Budget := int64(len(kernelBytes)+len(initrdBytes)) + 128
	if p3Budget >= int64(len(rootBytes)) {
		t.Fatalf("expected p3Budget (%d) < rootBytes (%d)", p3Budget, len(rootBytes))
	}

	src := bytes.NewReader(bundleBuf.Bytes())
	row, err := ImportWithCache(t.Context(), p3Root, p3Dir, p3Part, p3FS, "Ubuntu 24.04 WINCACHE", src, src.Size(), info.Digest, p3Budget, cache)
	if err != nil {
		t.Fatalf("ImportWithCache failed: %v", err)
	}
	if row.CachePARTUUID != cachePart || prepareCalls != 1 {
		t.Fatalf("unexpected row cachePart=%q prepareCalls=%d", row.CachePARTUUID, prepareCalls)
	}

	// Verify kernel & initrd are on P3, NOT root.ext4; and root.ext4 is on WINCACHE!
	if _, err := os.Stat(filepath.Join(p3Dir, row.InstanceID, "v0", "kernel")); err != nil {
		t.Fatalf("expected kernel on P3: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p3Dir, row.InstanceID, "v0", "root.ext4")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root.ext4 must NOT exist on P3, got err=%v", err)
	}
	instanceDir := filepath.Join(cacheDir, "Linux-"+row.InstanceID)
	if _, err := os.Stat(filepath.Join(cacheDir, row.InstanceID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected bare instance on WINCACHE: %v", err)
	}
	if _, err := os.Stat(filepath.Join(instanceDir, "v0", "root.ext4")); err != nil {
		t.Fatalf("expected root.ext4 on WINCACHE: %v", err)
	}

	// Draft -> Publish V1 across P3 + WINCACHE
	if _, err := BeginDraftWithCache(t.Context(), p3Root, row.InstanceID, cache); err != nil {
		t.Fatalf("BeginDraftWithCache: %v", err)
	}
	draftUpper := filepath.Join(instanceDir, "draft", "upper", "etc")
	if err := os.MkdirAll(draftUpper, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftUpper, "v1-marker"), []byte("on-wincache\n"), 0644); err != nil {
		t.Fatal(err)
	}
	v1Row, err := PublishDraftWithCache(t.Context(), p3Root, p3Dir, row.InstanceID, TarRootMerger{}, 1<<20, cache)
	if err != nil {
		t.Fatalf("PublishDraftWithCache: %v", err)
	}
	if v1Row.DefaultSlot != "v1" || v1Row.Revision != 2 || len(v1Row.Members) != 6 {
		t.Fatalf("unexpected V1 row: %+v", v1Row)
	}
	if _, err := os.Stat(filepath.Join(p3Dir, row.InstanceID, "v1", "root.ext4")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("v1/root.ext4 must NOT exist on P3")
	}
	if _, err := os.Stat(filepath.Join(instanceDir, "draft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published draft not consumed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(instanceDir, "v1", "root.ext4")); err != nil {
		t.Fatalf("expected v1/root.ext4 on WINCACHE: %v", err)
	}

	// Export portable bundle from split P3 + WINCACHE
	var exported bytes.Buffer
	expInfo, err := ExportWithCache(t.Context(), p3Root, row.InstanceID, linuxbundle.QCOW2, &exported, cache)
	if err != nil {
		t.Fatalf("ExportWithCache: %v", err)
	}
	if len(expInfo.Manifest.Members) != 6 {
		t.Fatalf("expected 6 members in exported bundle")
	}

	// Delete cleans up both P3 and WINCACHE
	if err := DeleteWithCache(p3Root, row.InstanceID, cache); err != nil {
		t.Fatalf("DeleteWithCache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p3Dir, row.InstanceID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("P3 instance dir still exists")
	}
	if _, err := os.Stat(instanceDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WINCACHE instance dir still exists")
	}
}

func TestWinCacheIsolatesWorkingLayersAndDeleteRecovery(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, _ := importIncrementalBase(t, root, cache, 1)
	id := row.InstanceID
	others := []string{"Windows-" + id, "Windows-factory", id, ".import-" + id, ".deleting-" + id, "Linux-" + strings.Repeat("b", 32)}
	for _, dir := range others {
		if err := cache.Root.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := cache.Root.WriteFile(dir+"/keep", []byte(dir), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureWorkingLayerWithCache(t.Context(), root, id, "../../Windows-factory", false, cache); err == nil {
		t.Fatal("accepted escaping slot")
	}
	if _, err := SwitchModeWithCache(t.Context(), root, root.Name(), id, "persist", "", nil, 1<<20, cache); err != nil {
		t.Fatal(err)
	}
	layer := "Linux-" + id + "/persistent/v0"
	if err := cache.Root.WriteFile(layer+"/upper/user", []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if state, err := InspectLayersWithCache(t.Context(), root, id, cache); err != nil || !state.HasPersistentLayer {
		t.Fatal(state, err)
	}
	if _, err := SwitchModeWithCache(t.Context(), root, root.Name(), id, "restore", "discard", nil, 1<<20, cache); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Root.Stat(layer); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("discard left working layer: %v", err)
	}
	crash := errors.New("power loss")
	DeleteFaultHook = func(string) error { return crash }
	t.Cleanup(func() { DeleteFaultHook = nil })
	if err := DeleteWithCache(root, id, cache); !errors.Is(err, crash) {
		t.Fatal(err)
	}
	wrong := *cache
	wrong.PARTUUID = "45e16bcb-3333-4111-9a11-100000000005"
	if err := RecoverWithCache(t.Context(), root, &wrong); err == nil {
		t.Fatal("accepted wrong cache during deletion recovery")
	}
	for range 2 {
		if err := RecoverWithCache(t.Context(), root, cache); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range others {
		if body, err := cache.Root.ReadFile(dir + "/keep"); err != nil || string(body) != dir {
			t.Fatalf("damaged %s: %v", dir, err)
		}
	}
	if items, err := os.ReadDir(cache.Dir); err != nil || len(items) != len(others) {
		t.Fatalf("unexpected WINCACHE entries %v: %v", items, err)
	}
}

func TestWinCacheRejectsRedirectedInstanceAndLayer(t *testing.T) {
	for _, rel := range []string{"", "/persistent", "/v0"} {
		t.Run("instance"+rel, func(t *testing.T) {
			root, cache := incrementalPool(t, true)
			row, _ := importIncrementalBase(t, root, cache, 1)
			name := "Linux-" + row.InstanceID + rel
			if rel == "/persistent" {
				if err := cache.Root.Mkdir("Windows-factory", 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := cache.Root.Rename(name, "Windows-factory"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(cache.Dir, "Windows-factory"), filepath.Join(cache.Dir, name)); err != nil {
				t.Skip(err)
			}
			if rel == "/v0" {
				if _, err := ExportWithCache(t.Context(), root, row.InstanceID, linuxbundle.Raw, &bytes.Buffer{}, cache); err == nil {
					t.Fatal("followed redirected slot")
				}
			} else if err := EnsureWorkingLayerWithCache(t.Context(), root, row.InstanceID, "v0", false, cache); err == nil {
				t.Fatal("followed redirected layer")
			}
		})
	}
}

func TestWinCacheRecoveryRestoresUncommittedDelete(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, _ := importIncrementalBase(t, root, cache, 2)
	id := row.InstanceID
	if err := cache.Root.Rename("Linux-"+id, ".linux-deleting-"+id); err != nil {
		t.Fatal(err)
	}
	if err := RecoverWithCache(t.Context(), root, cache); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportWithCache(t.Context(), root, id, linuxbundle.Raw, &bytes.Buffer{}, cache); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(id, ".deleting-"+id); err != nil {
		t.Fatal(err)
	}
	if err := RecoverWithCache(t.Context(), root, cache); !errors.Is(err, ErrPendingTx) {
		t.Fatal("did not reject conflicting live cache", err)
	}
	if _, err := cache.Root.Stat("Linux-" + id + "/v1/root.ext4"); err != nil {
		t.Fatal(err)
	}
}

func TestWinCacheRejectsMismatchedHostPathAndSharedImage(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, _ := importIncrementalBase(t, root, cache, 1)
	id := row.InstanceID
	wrong := *cache
	wrong.Dir = t.TempDir()
	if err := EnsureWorkingLayerWithCache(t.Context(), root, id, "v0", false, &wrong); err == nil {
		t.Error("accepted unrelated host cache directory")
	}
	if err := cache.Root.Link("Linux-"+id+"/v0/root.ext4", "shared.ext4"); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportWithCache(t.Context(), root, id, linuxbundle.Raw, &bytes.Buffer{}, cache); err == nil {
		t.Error("exported a multiply linked image")
	}
}

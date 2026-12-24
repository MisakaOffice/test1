package linuxstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func incrementalBundle(t *testing.T, revision uint64, parent string) (*bytes.Reader, linuxbundle.Info) {
	t.Helper()
	return testBundleSlots(t, revision, parent, revision > 1)
}

func testBundleSlots(t *testing.T, revision uint64, parent string, withV1 bool) (*bytes.Reader, linuxbundle.Info) {
	t.Helper()
	var inputs []linuxbundle.Input
	for _, slot := range []string{"V0", "V1"} {
		if slot == "V1" && !withV1 {
			break
		}
		for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
			body := slot + kind
			if slot == "V1" {
				body += fmt.Sprint(revision)
			}
			inputs = append(inputs, linuxbundle.Input{Slot: slot, Kind: kind, Size: int64(len(body)), Reader: strings.NewReader(body)})
		}
	}
	var buf bytes.Buffer
	info, err := linuxbundle.Pack(t.Context(), &buf, linuxbundle.Raw, linuxbundle.Release{
		SystemID: "debian-desktop", LineageID: strings.Repeat("a", 32), Revision: revision, ParentSHA256: parent,
	}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes()), info
}

func incrementalPool(t *testing.T, split bool) (*os.Root, *CachePool) {
	t.Helper()
	open := func() *os.Root {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { root.Close() })
		return root
	}
	root := open()
	if !split {
		return root, nil
	}
	store := open()
	return root, &CachePool{Root: store, Dir: store.Name(), PARTUUID: "45e16bcb-3333-4111-9a11-100000000004", Available: 1 << 20, LayerDriver: DirWorkingLayer{}}
}

func importIncrementalBase(t *testing.T, root *os.Root, cache *CachePool, revision uint64) (Row, linuxbundle.Info) {
	t.Helper()
	source, info := incrementalBundle(t, 1, "")
	if revision == 2 {
		source, info = incrementalBundle(t, 2, info.HexDigest())
	}
	row, err := ImportWithCache(t.Context(), root, root.Name(), "45e16bcb-3333-4111-9a11-100000000001", "45e16bcb-3333-4111-9a11-100000000002", "receiver", source, source.Size(), info.Digest, 1<<20, cache)
	if err != nil {
		t.Fatal(err)
	}
	return row, info
}

func TestIncrementalCrashRecovery(t *testing.T) {
	for _, split := range []bool{false, true} {
		steps := []string{"after-tx-journal", "after-backup-old-v1", "after-install-v1", "after-receipt-commit"}
		if split {
			steps = append(steps, "after-cache-backup-old-v1", "after-cache-install-v1")
		}
		for _, revision := range []uint64{1, 2} {
			for _, step := range steps {
				t.Run(fmt.Sprintf("split=%t/r%d/%s", split, revision, step), func(t *testing.T) {
					root, cache := incrementalPool(t, split)
					row, base := importIncrementalBase(t, root, cache, revision)
					id := row.InstanceID
					stores := map[*os.Root]string{root: id}
					if split {
						stores[cache.Root] = "Linux-" + id
					}
					layer := path.Join("persistent", row.DefaultSlot, "upper", "user")
					for store, dir := range stores {
						if err := store.MkdirAll(path.Join(dir, path.Dir(layer)), 0700); err != nil {
							t.Fatal(err)
						}
						if err := store.WriteFile(path.Join(dir, layer), []byte("keep"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					source, update := incrementalBundle(t, revision+1, base.HexDigest())
					crash := errors.New("power loss")
					PublishFaultHook = func(point string) error {
						if point == step {
							return crash
						}
						return nil
					}
					t.Cleanup(func() { PublishFaultHook = nil })
					var err error
					if split {
						_, err = ApplyIncrementalWithCache(t.Context(), root, root.Name(), id, source, source.Size(), update.Digest, 1<<20, cache)
					} else {
						_, err = ApplyIncremental(t.Context(), root, id, source, source.Size(), update.Digest, 1<<20)
					}
					PublishFaultHook = nil
					if !errors.Is(err, crash) {
						t.Fatalf("fault not reached: %v", err)
					}
					if _, err := Rename(root, id, "blocked"); !errors.Is(err, ErrPendingTx) {
						t.Fatalf("pending update not protected: %v", err)
					}
					if split && Recover(t.Context(), root) == nil {
						t.Fatal("split recovery accepted without cache")
					}
					for range 2 {
						if split {
							err = RecoverWithCache(t.Context(), root, cache)
						} else {
							err = Recover(t.Context(), root)
						}
						if err != nil {
							t.Fatal(err)
						}
					}
					want := base
					if step == "after-receipt-commit" {
						want = update
					}
					got, err := Get(root, id)
					if err != nil || got.HasPendingTx || got.BundleSHA256 != want.HexDigest() {
						t.Fatalf("unexpected recovered receipt: %+v %v", got, err)
					}
					if _, err := ExportWithCache(t.Context(), root, id, linuxbundle.Raw, io.Discard, cache); err != nil {
						t.Fatalf("slot does not match receipt: %v", err)
					}
					for store, dir := range stores {
						if data, err := store.ReadFile(path.Join(dir, layer)); err != nil || string(data) != "keep" {
							t.Fatalf("user layer lost: %q %v", data, err)
						}
						if _, err := store.Lstat(dir + "/.old-v1"); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("leftover backup: %v", err)
						}
						if _, err := store.Lstat(dir + "/v1"); want.Manifest.Release.Revision == 1 && !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("uncommitted V1 remains: %v", err)
						}
					}
				})
			}
		}
	}
}

func TestIncrementalRequiresProvenParent(t *testing.T) {
	for _, mode := range []string{"single", "split", "prepared"} {
		t.Run(mode, func(t *testing.T) {
			root, cache := incrementalPool(t, mode != "single")
			if mode == "prepared" {
				cache.PrepareSlot = func(_ context.Context, _, initrd, _ string) error {
					return os.WriteFile(initrd, []byte("local initrd"), 0600)
				}
			}
			row, base := importIncrementalBase(t, root, cache, 1)
			apply := func(revision uint64, parent string) (linuxbundle.Info, error) {
				source, info := incrementalBundle(t, revision, parent)
				_, err := ApplyIncrementalWithCache(t.Context(), root, root.Name(), row.InstanceID, source, source.Size(), info.Digest, 1<<20, cache)
				return info, err
			}
			for _, revision := range []uint64{2, 3} {
				if _, err := apply(revision, strings.Repeat("f", 64)); !errors.Is(err, ErrLineageConflict) {
					t.Fatalf("accepted unrelated parent for r%d: %v", revision, err)
				}
			}
			second, err := apply(2, base.HexDigest())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := apply(3, second.HexDigest()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCheckIncrementalParentPreview(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, base := importIncrementalBase(t, root, cache, 1)
	id := row.InstanceID
	_, update := incrementalBundle(t, 2, base.HexDigest())
	if err := CheckIncrementalParent(root, id, update.Manifest); err != nil {
		t.Fatal(err)
	}
	_, fork := incrementalBundle(t, 2, strings.Repeat("f", 64))
	if err := CheckIncrementalParent(root, id, fork.Manifest); !errors.Is(err, ErrLineageConflict) {
		t.Fatalf("preview accepted fork: %v", err)
	}
	if _, err := BeginDraftWithCache(t.Context(), root, id, cache); err != nil {
		t.Fatal(err)
	}
	if err := CheckIncrementalParent(root, id, update.Manifest); !errors.Is(err, ErrDraftActive) {
		t.Fatalf("preview ignored active draft: %v", err)
	}
	if err := root.WriteFile(path.Join(id, txFileName), []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckIncrementalParent(root, id, update.Manifest); !errors.Is(err, ErrPendingTx) {
		t.Fatalf("preview ignored pending transaction: %v", err)
	}
}

func TestIncrementalReceiptFailureAndInvalidJournal(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, base := importIncrementalBase(t, root, cache, 2)
	id := row.InstanceID
	block := path.Join(id, ".instance.json.tmp")
	if err := root.Mkdir(block, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(block+"/keep", []byte("block receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	source, update := incrementalBundle(t, 3, base.HexDigest())
	if _, err := ApplyIncrementalWithCache(t.Context(), root, root.Name(), id, source, source.Size(), update.Digest, 1<<20, cache); err == nil {
		t.Fatal("receipt write unexpectedly succeeded")
	}
	name := path.Join(id, txFileName)
	original, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var tx pendingTx
	if err := json.Unmarshal(original, &tx); err != nil {
		t.Fatal(err)
	}
	tx.StageDir = path.Join(id, "persistent")
	invalid, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name, invalid, 0600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverWithCache(t.Context(), root, cache); err == nil {
		t.Fatal("recovery trusted a user-layer path")
	}
	if err := root.WriteFile(name, original, 0600); err != nil {
		t.Fatal(err)
	}
	wrong := *cache
	wrong.PARTUUID = "45e16bcb-3333-4111-9a11-100000000005"
	if err := RecoverWithCache(t.Context(), root, &wrong); err == nil {
		t.Fatal("recovered using wrong cache")
	}
	if err := RecoverWithCache(t.Context(), root, cache); err != nil {
		t.Fatal(err)
	}
	got, err := ExportWithCache(t.Context(), root, id, linuxbundle.Raw, io.Discard, cache)
	if err != nil || got.Digest != base.Digest {
		t.Fatalf("failed to restore r2: %v, %v", got, err)
	}
}

func TestRecoverInstanceOnlyTouchesSelectedJournal(t *testing.T) {
	root, cache := incrementalPool(t, true)
	first, base := importIncrementalBase(t, root, cache, 2)
	second, _ := importIncrementalBase(t, root, cache, 2)
	crash := errors.New("power loss")
	PublishFaultHook = func(step string) error {
		if step == "after-cache-install-v1" {
			return crash
		}
		return nil
	}
	t.Cleanup(func() { PublishFaultHook = nil })
	for _, row := range []Row{first, second} {
		source, update := incrementalBundle(t, 3, base.HexDigest())
		if _, err := ApplyIncrementalWithCache(t.Context(), root, root.Name(), row.InstanceID, source, source.Size(), update.Digest, 1<<20, cache); !errors.Is(err, crash) {
			t.Fatal(err)
		}
	}
	if err := RecoverInstanceWithCache(t.Context(), root, first.InstanceID, cache); err != nil {
		t.Fatal(err)
	}
	if row, err := Get(root, first.InstanceID); err != nil || row.HasPendingTx || row.BundleSHA256 != base.HexDigest() {
		t.Fatal(row, err)
	}
	if row, err := Get(root, second.InstanceID); err != nil || !row.HasPendingTx {
		t.Fatal(row, err)
	}
}

func TestIncrementalDamagedInstallRollsBack(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, base := importIncrementalBase(t, root, cache, 2)
	id := row.InstanceID
	source, update := incrementalBundle(t, 3, base.HexDigest())
	PublishFaultHook = func(point string) error {
		if point == "after-install-v1" {
			return cache.Root.WriteFile("Linux-"+id+"/v1/root.ext4", []byte("broken"), 0600)
		}
		return nil
	}
	defer func() { PublishFaultHook = nil }()
	if _, err := ApplyIncrementalWithCache(t.Context(), root, root.Name(), id, source, source.Size(), update.Digest, 1<<20, cache); err == nil {
		t.Fatal("accepted damaged slot")
	}
	if err := RecoverWithCache(t.Context(), root, cache); err != nil {
		t.Fatal(err)
	}
	got, err := ExportWithCache(t.Context(), root, id, linuxbundle.Raw, io.Discard, cache)
	if err != nil || got.Digest != base.Digest {
		t.Fatalf("damaged update replaced old V1: %+v %v", got, err)
	}
}

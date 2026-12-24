package systemcatalog

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifiedBootReceiptSkipsUnchangedHashAndCatchesRewrites(t *testing.T) {
	catalog := separateCatalog(t)
	parent := bytes.Repeat([]byte("base"), 900001)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: string(parent), RoleActive: "leaf", RoleBootConfig: "boot"})
	dir := reserveReturnInstance(t, catalog, id)
	receipts := filepath.Join(catalog.Dir, bootReceiptFile)
	if info, err := os.Stat(receipts); err != nil || info.Size() == 0 || info.Size()%32 != 0 {
		t.Fatalf("enrollment receipts: %v", err)
	}
	boot := func() (string, error) {
		token, err := catalog.BeginVerifiedInstanceBoot(id, func(string, Instance, map[Role]*os.File) error { return nil })
		if err == nil {
			err = catalog.FinishVerifiedInstanceBoot(id, token, func(reader io.ReaderAt) error { return nil })
		}
		return token, err
	}
	if _, err := boot(); err != nil {
		t.Fatal(err)
	}
	covered := 0
	if err := catalog.withStore(false, false, func(store *store, state *state) error {
		receipts := store.loadBootReceipts()
		for _, artifact := range state.Instances[id].Artifacts {
			file, info, err := store.openRegular(filepath.Join(store.instanceDir(id), artifact.Name), os.O_RDONLY)
			if err != nil {
				return err
			}
			file.Close()
			if receipts.has(store.bootReceipt(state.PoolID, id, artifact, info)) {
				covered++
			}
		}
		return nil
	}); err != nil || covered != 3 {
		t.Fatalf("every unchanged artifact needs a receipt for the fast path: covered=%d err=%v", covered, err)
	}
	path := filepath.Join(dir, "v0.img")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	parent[len(parent)-1] ^= 1
	if err := os.WriteFile(path, parent, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if token, err := catalog.BeginVerifiedInstanceBoot(id, rejectBootCallback(t)); token != "" || !errors.Is(err, ErrOwnership) {
		t.Fatalf("rewrite with restored mtime reused receipt: token=%q err=%v", token, err)
	}
	if err := os.WriteFile(receipts, []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	parent[len(parent)-1] ^= 1
	if err := os.WriteFile(path, parent, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := boot(); err != nil {
		t.Fatalf("corrupt receipt file must fall back to full hashing: %v", err)
	}
}

func TestBootReceiptsPruneStaleRevisionsAndKeepBase(t *testing.T) {
	catalog := separateCatalog(t)
	parent := bytes.Repeat([]byte("base"), 900001)
	request := stageInstance(t, catalog, map[Role]string{RoleV0: string(parent), RoleV1: "v1", RoleActive: "leaf", RoleBootConfig: "boot"})
	request.V1Revision = 1
	instance, err := catalog.Enroll(request)
	if err != nil {
		t.Fatal(err)
	}
	id := instance.InstanceID
	reserveReturnInstance(t, catalog, id)
	err = catalog.withStore(true, false, func(store *store, state *state) error {
		instance := state.Instances[id]
		base := instance.artifact(RoleV0)
		file, info, err := store.openRegular(filepath.Join(store.instanceDir(id), base.Name), os.O_RDONLY)
		if err != nil {
			return err
		}
		baseReceipt := store.bootReceipt(state.PoolID, id, base, info)
		file.Close()

		previous := make(bootReceipts, 0, 128)
		for i := 0; i < 128; i++ {
			stale := bytes.Repeat([]byte{byte(i + 1)}, sha256.Size)
			previous = append(previous, stale)
		}
		previous = append(previous, baseReceipt)
		if err := store.saveBootReceipts(state, previous, nil); err != nil {
			return err
		}
		got := store.loadBootReceipts()
		if !got.has(baseReceipt) {
			return errors.New("base receipt was evicted by stale revision receipts")
		}
		if len(got) != 1 {
			return errors.New("stale receipts were retained")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

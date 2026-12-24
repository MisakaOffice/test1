package systemcatalog

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBootReturnStoreLimits(t *testing.T) {
	catalog := separateCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base", RoleActive: "leaf", RoleBootConfig: "bcd"})
	sibling := enrollInstance(t, catalog, map[Role]string{RoleV0: "other"})
	deploy := func(outcome error) error {
		return catalog.WithBootDeployment(id, func(_ string, _ Instance, _ map[Role]*os.File, reserve func() error) error {
			if err := reserve(); err != nil {
				return err
			}
			return outcome
		})
	}
	interrupted := errors.New("stopped after reservation")
	if err := deploy(interrupted); !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	afterReservation := signedCatalogBytes(t, catalog)
	if err := deploy(nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterReservation, signedCatalogBytes(t, catalog)) {
		t.Fatal("deployment now records a distinct outcome; revisit boot-return authorization")
	}
	if _, err := catalog.BeginActivity(id, ActivityPendingBoot); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.BeginActivity(sibling, ActivityUpdate); err != nil {
		t.Fatalf("recheck the assumption that pending boot does not exclude sibling activities: %v", err)
	}
}

func TestBootReturnReadActive(t *testing.T) {
	for _, change := range []string{"in-place", "replacement", "receipt-mtime", "extra", "empty", "no-active", "nil-verifier", "verifier-error", "active-during", "receipt-during"} {
		t.Run(change, func(t *testing.T) {
			catalog := separateCatalog(t)
			files := map[Role]string{RoleV0: "base", RoleActive: "leaf", RoleReceipt: "receipt"}
			if change == "no-active" {
				delete(files, RoleActive)
			}
			id := enrollInstance(t, catalog, files)
			before := signedCatalogBytes(t, catalog)
			err := catalog.withStore(true, false, func(store *store, state *state) error {
				instance := state.Instances[id]
				directory := filepath.Join(store.root.Name(), store.instanceDir(id))
				path := filepath.Join(directory, "active.img")
				receipt := filepath.Join(directory, "receipt.img")
				when := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
				if change == "replacement" {
					if err := os.Rename(path, filepath.Join(catalog.BackingDir, "original")); err != nil {
						return err
					}
				}
				content := "returned leaf"
				if change == "empty" {
					content = ""
				}
				if change == "replacement" {
					content = "leaf"
				}
				if change != "no-active" {
					if err := os.WriteFile(path, []byte(content), 0600); err != nil {
						return err
					}
					if err := os.Chtimes(path, when, when); err != nil {
						return err
					}
				}
				if change == "receipt-mtime" {
					if err := os.Chtimes(receipt, when, when); err != nil {
						return err
					}
				}
				if change == "extra" {
					if err := os.WriteFile(filepath.Join(directory, "extra"), nil, 0600); err != nil {
						return err
					}
				}
				called := false
				failure := errors.New("disk validator rejected active")
				verify := func(reader io.ReaderAt) error {
					called = true
					data := make([]byte, len(content))
					if _, err := reader.ReadAt(data, 0); err != nil || string(data) != content {
						t.Fatalf("verifier read %q: %v", data, err)
					}
					switch change {
					case "active-during":
						return os.Truncate(path, 1)
					case "receipt-during":
						return os.Chtimes(receipt, when, when)
					case "verifier-error":
						return failure
					}
					return nil
				}
				if change == "nil-verifier" {
					verify = nil
				}
				got, err := store.readBootReturnActive(instance, verify)
				wantCalled := change == "in-place" || change == "verifier-error" || change == "active-during" || change == "receipt-during"
				if called != wantCalled {
					t.Fatalf("verifier called = %v, want %v", called, wantCalled)
				}
				if change != "in-place" {
					if err == nil || got != (Artifact{}) || (change == "verifier-error" && err != failure) {
						t.Fatalf("expected closed failure, got %+v, %v", got, err)
					}
					if (change == "active-during" || change == "receipt-during") && !errors.Is(err, ErrOwnership) {
						t.Fatalf("expected backing change, got %v", err)
					}
					return nil
				}
				for _, original := range instance.Artifacts {
					if original.Role == RoleActive {
						if original.Bytes != int64(len("leaf")) {
							t.Fatal("read mutated in-memory inventory")
						}
						original.Bytes, original.Modified = int64(len(content)), when.UTC()
						original.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
						if got != original || err != nil {
							t.Fatalf("observed %+v, %v; want %+v", got, err, original)
						}
					}
				}
				return nil
			})
			if err != nil || !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
				t.Fatalf("read failed or modified signed catalog: %v", err)
			}
		})
	}
}

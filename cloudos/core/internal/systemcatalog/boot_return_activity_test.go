package systemcatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func reserveReturnInstance(t *testing.T, catalog Catalog, id string) string {
	t.Helper()
	var directory string
	err := catalog.WithBootDeployment(id, func(pool string, _ Instance, _ map[Role]*os.File, reserve func() error) error {
		directory = filepath.Join(catalog.BackingDir, "CloudOS/Systems", "Windows-"+id)
		return reserve()
	})
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestVerifiedInstanceBootLifecycle(t *testing.T) {
	catalog := separateCatalog(t)
	contents := map[Role]string{RoleV0: "base", RoleActive: "leaf", RoleBootConfig: "boot", RoleReceipt: "receipt"}
	id := enrollInstance(t, catalog, contents)
	sibling := enrollInstance(t, catalog, map[Role]string{RoleV0: "other"})
	dir := reserveReturnInstance(t, catalog, id)
	prior, err := catalog.Inspect(id)
	if err != nil {
		t.Fatal(err)
	}
	var borrowed *os.File
	check := func(pool string, instance Instance, files map[Role]*os.File) error {
		if instance.InstanceID != id || !validHex(pool, 16) || filepath.Dir(files[RoleActive].Name()) != dir || len(files) != len(contents) {
			t.Fatal("wrong verification target")
		}
		for role, want := range contents {
			data, err := io.ReadAll(files[role])
			if err != nil || string(data) != want {
				t.Fatalf("%s: %q %v", role, data, err)
			}
			if _, err := files[role].WriteAt([]byte("x"), 0); err == nil {
				t.Fatal("writable handle")
			}
		}
		borrowed = files[RoleActive]
		delete(files, RoleActive)
		instance.Artifacts[0].Name = "not-authorized"
		if _, err := catalog.Inventory(); !errors.Is(err, ErrBusy) {
			t.Fatalf("verification not exclusive: %v", err)
		}
		return nil
	}
	token, err := catalog.BeginVerifiedInstanceBoot(id, check)
	if err != nil || !validHex(token, 16) || borrowed == nil || borrowed.Fd() != ^uintptr(0) {
		t.Fatalf("begin or handle lifetime: %v", err)
	}
	reopened := Catalog{Dir: catalog.Dir, BackingDir: catalog.BackingDir}
	before := signedCatalogBytes(t, reopened)
	if err := reopened.EndActivity(id, token); err == nil {
		t.Fatal("ordinary end consumed dedicated token")
	}
	for _, target := range []string{id, sibling} {
		if _, err := reopened.BeginActivity(target, ActivityUpdate); !errors.Is(err, ErrBusy) {
			t.Fatalf("ordinary activity during boot: %v", err)
		}
		if _, err := reopened.BeginVerifiedInstanceBoot(target, rejectBootCallback(t)); !errors.Is(err, ErrBusy) {
			t.Fatalf("second verified boot: %v", err)
		}
	}
	reject := func(io.ReaderAt) error { t.Fatal("unauthorized verifier"); return nil }
	if reopened.FinishVerifiedInstanceBoot(id, newID(), reject) == nil || reopened.FinishVerifiedInstanceBoot(sibling, token, reject) == nil || reopened.FinishVerifiedInstanceBoot(id, token, nil) == nil {
		t.Fatal("wrong target, token or missing verifier accepted")
	}
	path := filepath.Join(dir, "active.img")
	content := []byte("returned working disk")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("active is not valid")
	if err := reopened.FinishVerifiedInstanceBoot(id, token, func(io.ReaderAt) error { return failure }); err != failure || !bytes.Equal(before, signedCatalogBytes(t, reopened)) {
		t.Fatalf("failed return changed signed state: %v", err)
	}
	err = reopened.FinishVerifiedInstanceBoot(id, token, func(reader io.ReaderAt) error {
		data := make([]byte, len(content))
		if _, err := reader.ReadAt(data, 0); err != nil || !bytes.Equal(content, data) {
			t.Fatalf("wrong returned disk: %q %v", data, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for index := range prior.Artifacts {
		if artifact := &prior.Artifacts[index]; artifact.Role == RoleActive {
			artifact.Bytes, artifact.Modified, artifact.SHA256 = info.Size(), info.ModTime().UTC(), fmt.Sprintf("%x", sha256.Sum256(content))
		}
	}
	after, err := reopened.Inspect(id)
	if err != nil || !reflect.DeepEqual(after, prior) {
		t.Fatalf("expected only active measurements to change: %+v, %v", after, err)
	}
	if reopened.FinishVerifiedInstanceBoot(id, token, reject) == nil {
		t.Fatal("replayed token")
	}
	ordinary, err := reopened.BeginActivity(id, ActivityPendingBoot)
	if err != nil || reopened.FinishVerifiedInstanceBoot(id, ordinary, reject) == nil {
		t.Fatalf("ordinary token confused with verified boot: %v", err)
	}
}

func TestVerifiedBootCancelledBeforeOrAfterHash(t *testing.T) {
	catalog := separateCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base", RoleActive: "leaf", RoleBootConfig: "boot"})
	reserveReturnInstance(t, catalog, id)
	before := signedCatalogBytes(t, catalog)
	for _, early := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		if early {
			cancel()
		}
		called := false
		token, err := catalog.BeginVerifiedInstanceBootContext(ctx, id, func(string, Instance, map[Role]*os.File) error {
			called = true
			cancel()
			return nil
		})
		cancel()
		if called == early || token != "" || !errors.Is(err, context.Canceled) || !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
			t.Fatalf("cancelled verification committed: early=%v called=%v token=%q err=%v", early, called, token, err)
		}
	}
}

func TestVerifiedInstanceBootPreflight(t *testing.T) {
	for _, reason := range []string{"unreserved", "no-bcd", "sibling-busy", "pending", "active-digest", "receipt-digest", "esp-firmware", "during", "nil"} {
		t.Run(reason, func(t *testing.T) {
			catalog := separateCatalog(t)
			files := map[Role]string{RoleV0: "base", RoleActive: "leaf", RoleBootConfig: "boot", RoleReceipt: "data"}
			if reason == "no-bcd" {
				delete(files, RoleBootConfig)
			}
			id := enrollInstance(t, catalog, files)
			var dir string
			if reason != "unreserved" {
				dir = reserveReturnInstance(t, catalog, id)
			}
			switch reason {
			case "sibling-busy":
				sibling := enrollInstance(t, catalog, map[Role]string{RoleV0: "other"})
				if _, err := catalog.BeginActivity(sibling, ActivityTransfer); err != nil {
					t.Fatal(err)
				}
			case "pending":
				pendingPoolDelete(t, catalog, true)
			case "active-digest", "receipt-digest":
				name := "active.img"
				if reason == "receipt-digest" {
					name = "receipt.img"
				}
				path := filepath.Join(dir, name)
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("xxxx"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			before := signedCatalogBytes(t, catalog)
			check := rejectBootCallback(t)
			failure := errors.New("external deployment verification failed")
			if reason == "esp-firmware" {
				check = func(string, Instance, map[Role]*os.File) error { return failure }
			} else if reason == "during" {
				check = func(string, Instance, map[Role]*os.File) error {
					stamp := time.Unix(100, 0)
					return os.Chtimes(filepath.Join(dir, "receipt.img"), stamp, stamp)
				}
			} else if reason == "nil" {
				check = nil
			}
			token, err := catalog.BeginVerifiedInstanceBoot(id, check)
			if err == nil || token != "" || !slices.Equal(before, signedCatalogBytes(t, catalog)) || (reason == "esp-firmware" && err != failure) {
				t.Fatalf("failed preflight: token issued=%v, err=%v", token != "", err)
			}
		})
	}
}

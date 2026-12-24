//go:build linux || windows

package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func espFixtureRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func TestFactoryLoaderPublication(t *testing.T) {
	loader := make([]byte, 1024)
	copy(loader, "MZ")
	le.PutUint32(loader[60:], 128)
	copy(loader[128:], "PE\x00\x00")
	le.PutUint16(loader[132:], 0x8664)
	le.PutUint16(loader[148:], 240)
	le.PutUint16(loader[152:], 0x20b)
	le.PutUint16(loader[220:], 10)
	digest := fmt.Sprintf("%x", sha256.Sum256(loader))
	for _, scenario := range []string{"fresh", "matching", "conflict", "tampered-source", "invalid-pe", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			dir := espFixtureRoot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var initial []byte
			source, expected := loader, digest
			switch scenario {
			case "matching":
				initial = loader
			case "conflict":
				initial = []byte("unrelated EFI")
			case "tampered-source":
				expected = strings.Repeat("0", 64)
			case "invalid-pe":
				source = []byte("invalid executable")
				expected = fmt.Sprintf("%x", sha256.Sum256(source))
			case "cancelled":
				cancel()
			}
			if initial != nil {
				if err := dir.WriteFile("factory.efi", initial, 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			err := ensureFactoryLoader(ctx, dir, expected, func() ([]byte, error) {
				calls++
				return source, nil
			})
			if (err == nil) != (scenario == "fresh" || scenario == "matching") || initial != nil && calls != 0 {
				t.Fatalf("result=%v, reads=%d", err, calls)
			}
			want := initial
			if scenario == "fresh" {
				want = loader
			}
			got, err := dir.ReadFile("factory.efi")
			if !bytes.Equal(got, want) || want == nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected ESP contents: %d bytes, %v", len(got), err)
			}
		})
	}
}

func TestInstanceESPPublicationStates(t *testing.T) {
	bcd, manager := []byte("candidate hive"), []byte("factory manager")
	for _, test := range []struct {
		name  string
		files map[string]string
		ok    bool
	}{
		{"fresh", nil, true},
		{"bcd-only", map[string]string{"BCD": string(bcd)}, true},
		{"installed", map[string]string{"BCD": string(bcd), "bootmgfw.efi": string(manager)}, true},
		{"manager-first", map[string]string{"bootmgfw.efi": string(manager)}, false},
		{"different-bcd", map[string]string{"BCD": "other"}, false},
		{"different-manager", map[string]string{"BCD": string(bcd), "bootmgfw.efi": "other"}, false},
		{"unexpected-log", map[string]string{"BCD": string(bcd), "BCD.LOG": "log"}, false},
		{"unexpected-temp", map[string]string{"temp": ""}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := espFixtureRoot(t)
			for name, data := range test.files {
				if err := root.WriteFile(name, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := publishInstanceESPFiles(t.Context(), espFixtureRoot(t), root, bcd, manager)
			if (err == nil) != test.ok {
				t.Fatalf("publish: %v", err)
			}
			want := test.files
			if test.ok {
				want = map[string]string{"BCD": string(bcd), "bootmgfw.efi": string(manager)}
			}
			entries, err := os.ReadDir(root.Name())
			if err != nil || len(entries) != len(want) {
				t.Fatalf("entries=%v err=%v", entries, err)
			}
			for name, value := range want {
				got, err := root.ReadFile(name)
				if err != nil || string(got) != value {
					t.Fatalf("%s changed: %q %v", name, got, err)
				}
			}
		})
	}
}

func TestInstanceESPInterruptedPublication(t *testing.T) {
	bcd, manager := []byte("candidate hive"), []byte("factory manager")
	for _, tc := range []struct {
		name, asset, prefix string
		ok                  bool
	}{{"partial-bcd", "BCD", "cand", true}, {"partial-manager", espManager, "factory", true}, {"full-unpublished", espManager, string(manager), true}, {"foreign-partial", "BCD", "CAN", false}} {
		t.Run(tc.name, func(t *testing.T) {
			pool, dir := espFixtureRoot(t), espFixtureRoot(t)
			data := bcd
			if tc.asset == espManager {
				data = manager
				if err := dir.WriteFile("BCD", bcd, 0600); err != nil {
					t.Fatal(err)
				}
			}
			stage := espStageName(dir, tc.asset, data)
			if err := pool.WriteFile(stage, []byte(tc.prefix), 0600); err != nil {
				t.Fatal(err)
			}
			err := publishInstanceESPFiles(t.Context(), pool, dir, bcd, manager)
			if (err == nil) != tc.ok {
				t.Fatalf("publish: %v", err)
			}
			if !tc.ok {
				got, err := pool.ReadFile(stage)
				if err != nil || string(got) != tc.prefix {
					t.Fatal("overwrote foreign staging file")
				}
				if _, err := dir.Lstat(espManager); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("published manager")
				}
				return
			}
			if _, err := pool.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("staging file survived publication")
			}
			for name, want := range map[string][]byte{"BCD": bcd, espManager: manager} {
				got, err := dir.ReadFile(name)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("bad %s: %v", name, err)
				}
			}
		})
	}
}

func TestInstanceESPNoReplace(t *testing.T) {
	pool, dir := espFixtureRoot(t), espFixtureRoot(t)
	if err := pool.WriteFile("stage", []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteFile("BCD", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := renameESPNoReplace(pool, dir, "stage", "BCD"); err == nil {
		t.Fatal("replaced existing BCD")
	}
	if got, err := dir.ReadFile("BCD"); err != nil || string(got) != "original" {
		t.Fatal("existing BCD changed")
	}
}

func TestInstanceESPSymlinks(t *testing.T) {
	pool, dir := espFixtureRoot(t), espFixtureRoot(t)
	if err := pool.Mkdir("original", 0700); err != nil {
		t.Fatal(err)
	}
	if err := pool.Symlink("original", "CloudOS"); err != nil {
		t.Skip(err)
	}
	if _, err := espDirectory(pool, true, "CloudOS", "Instances"); err == nil {
		t.Fatal("followed linked parent")
	}
	if _, err := pool.Lstat("original/Instances"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("modified linked parent")
	}
	if err := dir.Symlink("missing", "BCD"); err != nil {
		t.Fatal(err)
	}
	if err := publishInstanceESPFiles(t.Context(), pool, dir, []byte("BCD"), []byte("EFI")); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestInstanceESPHardLink(t *testing.T) {
	root := espFixtureRoot(t)
	original := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(original, []byte("BCD"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(original, filepath.Join(root.Name(), "BCD")); err != nil {
		t.Skip(err)
	}
	if err := publishInstanceESPFiles(t.Context(), espFixtureRoot(t), root, []byte("BCD"), []byte("EFI")); err == nil {
		t.Fatal("accepted hard link")
	}
	if _, err := root.Lstat("bootmgfw.efi"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestInstanceESPColdFixture(t *testing.T) {
	sample := os.Getenv("FACTORY_TEST_INSTANCE_BCD")
	if sample == "" {
		t.Skip("requires offline cold BCD fixture")
	}
	template, err := os.ReadFile(sample)
	if err != nil {
		t.Fatal(err)
	}
	template, registered := migratedBCDFixture(t, template)
	target := InstanceBCDTarget{registered.disk, registered.esp, registered.cache, strings.Repeat("a", 32), strings.Repeat("b", 32)}
	bcd, err := PrepareInstanceBCD(template, target)
	if err != nil {
		t.Fatal(err)
	}
	instance := systemcatalog.Instance{InstanceID: target.InstanceID, OSType: "windows", Artifacts: []systemcatalog.Artifact{{Name: "instance.bcd", Role: systemcatalog.RoleBootConfig, SHA256: fmt.Sprintf("%x", sha256.Sum256(bcd))}}}
	root := espFixtureRoot(t)
	manager := make([]byte, 512)
	copy(manager, "MZ")
	le.PutUint32(manager[60:], 64)
	copy(manager[64:], "PE\x00\x00")
	le.PutUint16(manager[68:], 0x8664)
	le.PutUint16(manager[84:], 120)
	le.PutUint16(manager[88:], 0x20b)
	le.PutUint16(manager[156:], 10)
	if sample := os.Getenv("FACTORY_TEST_EFI"); sample != "" {
		manager, err = os.ReadFile(sample)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Run("standalone", func(t *testing.T) {
		empty := espFixtureRoot(t)
		if err := empty.Mkdir("EFI", 0700); err != nil {
			t.Fatal(err)
		}
		source := func(*os.Root) ([]byte, error) { return manager, nil }
		if err := deployInstanceWithManager(t.Context(), empty, target, instance, bcd, source); err != nil {
			t.Fatal(err)
		}
		if _, err := empty.Stat("EFI/Microsoft"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected shared Microsoft directory", err)
		}
		other := bytes.Clone(manager)
		other[len(other)-1] ^= 1
		if err := verifyInstanceWithManager(empty, target, instance, func(*os.Root) ([]byte, error) { return other, nil }); err == nil {
			t.Fatal("accepted changed loader")
		}
	})
	originals := map[string][]byte{"EFI/Microsoft/Boot/bootmgfw.efi": manager, "EFI/Microsoft/Boot/BCD": template, "EFI/CloudOS/shimx64.efi": []byte("CloudOS")}
	for path, data := range originals {
		if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	wrong := target
	wrong.PoolID = strings.Repeat("c", 32)
	if err := deployInstanceESPRoot(t.Context(), root, wrong, instance, bcd); err == nil {
		t.Fatal("accepted another pool")
	}
	if err := deployInstanceESPRoot(t.Context(), root, target, instance, template); err == nil {
		t.Fatal("accepted wrong digest")
	}
	if _, err := root.Lstat("EFI/CloudOS/Instances"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid BCD created directories")
	}
	path := filepath.Join("EFI/CloudOS/Instances", target.PoolID, target.InstanceID, "BCD")
	stamp := time.Unix(1700000000, 0)
	for iteration := range 2 {
		if err := deployInstanceESPRoot(t.Context(), root, target, instance, bcd); err != nil {
			t.Fatal(err)
		}
		if iteration == 0 {
			if err := root.Chtimes(path, stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
	}
	if info, err := root.Stat(path); err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("idempotent deploy rewrote BCD: %v %v", info, err)
	}
	if err := verifyInstanceESPRoot(root, target, instance); err != nil {
		t.Fatal(err)
	}
	for path, want := range originals {
		got, err := root.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("changed original %s", path)
		}
	}
	if err := root.WriteFile(filepath.Join("EFI/CloudOS/Instances", target.PoolID, target.InstanceID, "BCD.LOG"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyInstanceESPRoot(root, target, instance); err == nil {
		t.Fatal("readback accepted log")
	}
}

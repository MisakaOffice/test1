package nativevhd

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestRecoverSwitchAndResetAtCommitBoundaries(t *testing.T) {
	for _, reset := range []bool{false, true} {
		operation := "switch"
		if reset {
			operation = "reset"
		}
		for phase, label := range []string{"journaled", "old-linked", "new-installed", "manifest-committed"} {
			t.Run(operation+"/"+label, func(t *testing.T) {
				manager, selection, previous := preparedFixture(t)
				writeImageAt(t, previous.ActivePath, 8, []byte("preserve this working state"))
				oldBytes := readImage(t, previous.ActivePath)
				target := selection
				if !reset {
					target.Role = "admin"
				}
				cache, err := manager.open(t.Context(), true)
				if err != nil {
					t.Fatal(err)
				}
				entry := stageInterruption(t, cache, selection, target, reset, phase)
				cache.close()
				if _, err := manager.Status(t.Context(), Selection{}); !errors.Is(err, ErrRecoveryPending) {
					t.Fatalf("status did not block pending transaction: %v", err)
				}
				if _, err := manager.CurrentSelection(t.Context()); !errors.Is(err, ErrRecoveryPending) {
					t.Fatalf("current manifest did not block pending transaction: %v", err)
				}
				state, err := manager.Recover(t.Context())
				if err != nil || !state.Active || !state.Verified || state.Current == nil || *state.Current != target {
					t.Fatalf("could not recover: %+v, %v", state, err)
				}
				if !bytes.Equal(readImage(t, filepath.Join(filepath.Dir(previous.ActivePath), entry.preserved())), oldBytes) {
					t.Fatal("recovery lost the previous working child")
				}
				if bytes.Equal(readImage(t, previous.ActivePath), oldBytes) {
					t.Fatal("recovery did not install the new working child")
				}
				if _, err := os.Stat(filepath.Join(filepath.Dir(previous.ActivePath), journalName)); !os.IsNotExist(err) {
					t.Fatalf("transaction journal was not removed: %v", err)
				}
			})
		}
	}
}

func TestRecoverSiblingBaseImportAtCommitBoundaries(t *testing.T) {
	for phase, label := range []string{"journaled", "parent-installed", "manifest-installed"} {
		t.Run(label, func(t *testing.T) {
			manager, selection, status := preparedFixture(t)
			writeWorkingPayload(t, status.ActivePath, []byte("do not replace active"))
			oldActive := readImage(t, status.ActivePath)
			target := selection
			target.Version = "interrupt"
			source := fixedFixture(t)
			data := readImage(t, source)
			info, err := vhdx.Inspect(source)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(status.ActivePath)
			name := ".incoming-base.vhdx"
			if phase >= 1 {
				name = "base-" + target.BaseKey() + ".vhdx"
			}
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
			record := baseRecord{Schema: 2, SystemID: target.SystemID, Version: target.Version, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Bytes: info.FileSize, VirtualSize: info.VirtualDiskSize, DataGUID: info.DataWriteGUID.String()}
			manifest, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".base-import.json"), manifest, 0o600); err != nil {
				t.Fatal(err)
			}
			if phase >= 2 {
				manifestDir := filepath.Join(manager.Root, "Bases", target.BaseKey())
				if err := os.MkdirAll(manifestDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(manifestDir, "base.json"), manifest, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := manager.CurrentSelection(t.Context()); !errors.Is(err, ErrRecoveryPending) {
				t.Fatalf("discovery did not report pending base import: %v", err)
			}
			if _, err := manager.Status(t.Context(), target); !errors.Is(err, ErrRecoveryPending) {
				t.Fatalf("status did not report pending base import: %v", err)
			}
			if state, err := manager.Recover(t.Context()); err != nil || !state.Active || state.Current == nil || *state.Current != selection {
				t.Fatalf("recover base import changed the slot: %+v, %v", state, err)
			}
			if !bytes.Equal(readImage(t, status.ActivePath), oldActive) {
				t.Fatal("recovered import overwrote active data")
			}
			if state, err := manager.Status(t.Context(), target); err != nil || !state.Cached || state.Prepared || !bytes.Equal(readImage(t, state.BasePath), data) {
				t.Fatalf("recovered base not cached: %+v, %v", state, err)
			}
			state, err := manager.Select(t.Context(), target)
			if err != nil || !state.Active {
				t.Fatalf("could not select recovered base: %+v, %v", state, err)
			}
			assertSiblingLocator(t, state.ActivePath, target)
		})
	}
}

func TestRecoverSiblingBaseImportRejectsAnUnexpectedParent(t *testing.T) {
	manager, selection, active := preparedFixture(t)
	previous := readImage(t, active.ActivePath)
	target := selection
	target.Version = "ambiguous"
	dir := filepath.Dir(active.ActivePath)
	finalName := filepath.Join(dir, baseFileName(target))
	other := readImage(t, fixedFixture(t))
	if err := os.WriteFile(finalName, other, 0o600); err != nil {
		t.Fatal(err)
	}
	staged := fixedFixture(t)
	stagedBytes := readImage(t, staged)
	if err := os.WriteFile(filepath.Join(dir, baseStageName), stagedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(staged)
	if err != nil {
		t.Fatal(err)
	}
	record := baseRecord{Schema: bootLayout, SystemID: target.SystemID, Version: target.Version, SHA256: fmt.Sprintf("%x", sha256.Sum256(stagedBytes)), Bytes: info.FileSize, VirtualSize: info.VirtualDiskSize, DataGUID: info.DataWriteGUID.String()}
	manifest, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, baseImportName), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Recover(t.Context()); !errors.Is(err, ErrRecoveryPending) {
		t.Fatalf("ambiguous base recovery succeeded: %v", err)
	}
	for _, check := range []struct {
		path string
		want []byte
	}{{finalName, other}, {filepath.Join(dir, baseStageName), stagedBytes}, {active.ActivePath, previous}} {
		if !bytes.Equal(readImage(t, check.path), check.want) {
			t.Fatalf("recovery modified %q", check.path)
		}
	}
}

func stageInterruption(t *testing.T, cache *store, from, to Selection, reset bool, phase int) journal {
	t.Helper()
	base, err := cache.loadBase(t.Context(), to)
	if err != nil {
		t.Fatal(err)
	}
	blank, err := cache.blank(t.Context(), to, base, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.createChild(t.Context(), to, nextName, base.info, blank.BlockSize); err != nil {
		t.Fatal(err)
	}
	before, err := cache.verifyChild(from, base, activeName, 1)
	if err != nil {
		t.Fatal(err)
	}
	after, err := cache.verifyChild(to, base, nextName, 1)
	if err != nil {
		t.Fatal(err)
	}
	entry := journal{Schema: bootLayout, ID: rand.Text(), From: &from, To: to, Before: stamp(before), After: stamp(after), Reset: reset}
	if err := writeJSON(cache.boot, journalName, entry, false); err != nil {
		t.Fatal(err)
	}
	if phase >= 1 {
		if err := cache.preserveCurrent(t.Context(), entry); err != nil {
			t.Fatal(err)
		}
	}
	if phase >= 2 {
		if err := cache.boot.Rename(nextName, activeName); err != nil {
			t.Fatal(err)
		}
	}
	if phase >= 3 {
		if err := writeJSON(cache.boot, currentName, currentRecord{Schema: bootLayout, Selection: to}, true); err != nil {
			t.Fatal(err)
		}
	}
	return entry
}

func TestRecoveryFailsClosedWhenSavedChildIsNotTheActiveFile(t *testing.T) {
	manager, selection, previous := preparedFixture(t)
	cache, err := manager.open(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	target := selection
	target.Role = "admin"
	entry := stageInterruption(t, cache, selection, target, false, 0)
	oldBytes := readImage(t, previous.ActivePath)
	stale := cache.bootPath(entry.preserved())
	if err := os.WriteFile(stale, oldBytes, 0o600); err != nil {
		cache.close()
		t.Fatal(err)
	}
	cache.close()
	if _, err := manager.Recover(t.Context()); !errors.Is(err, ErrRecoveryPending) {
		t.Fatalf("unexpected recovery outcome: %v", err)
	}
	if !bytes.Equal(readImage(t, previous.ActivePath), oldBytes) || !bytes.Equal(readImage(t, stale), oldBytes) {
		t.Fatal("recovery touched data in an ambiguous state")
	}
}

func TestCapacityReserveAndCommitmentsRejectSwitchWithoutChangingActive(t *testing.T) {
	manager, selection, first := preparedFixture(t)
	manager.ReserveBytes = 1
	manager.OtherReservedBytes = 123
	budget, err := manager.Budget(t.Context())
	if err != nil || budget.ReserveBytes != 1 || budget.OtherReservedBytes != 123 || budget.ActiveGrowthBytes != first.WorkingGrowthBytes || budget.ShortfallBytes != 0 ||
		budget.AvailableBytes != budget.FreeBytes-124-budget.ActiveGrowthBytes {
		t.Fatalf("wrong budget: %+v, %v", budget, err)
	}
	manager.OtherReservedBytes = math.MaxUint64
	if budget, err = manager.Budget(t.Context()); err != nil || budget.AvailableBytes != 0 || budget.ShortfallBytes == 0 {
		t.Fatalf("overcommitted budget was not reported: %+v, %v", budget, err)
	}
	oldBytes := readImage(t, first.ActivePath)
	target := selection
	target.Role = "admin"
	if _, err := manager.Select(t.Context(), target); !errors.Is(err, ErrCapacity) {
		t.Fatalf("uncapped commitments were accepted: %v", err)
	}
	if current, err := manager.CurrentSelection(t.Context()); err != nil || current == nil || *current != selection || !bytes.Equal(readImage(t, first.ActivePath), oldBytes) {
		t.Fatalf("capacity rejection changed the active child: %+v, %v", current, err)
	}
}

func TestCacheUsesSeparateCrossProcessCompatibleLock(t *testing.T) {
	const helper = "NATIVEVHD_TEST_LOCK_ROOT"
	if root := os.Getenv(helper); root != "" {
		if _, err := (Manager{Root: root}).CurrentSelection(t.Context()); !errors.Is(err, ErrBusy) {
			t.Fatalf("separate process acquired an occupied lock: %v", err)
		}
		return
	}
	manager, selection, _ := preparedFixture(t)
	cache, err := manager.open(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.close()
	if _, err := manager.CurrentSelection(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("selection query did not honor the cache lock: %v", err)
	}
	if _, err := manager.Reset(t.Context(), selection); !errors.Is(err, ErrBusy) {
		t.Fatalf("reset did not honor the cache lock: %v", err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), binary, "-test.run=^TestCacheUsesSeparateCrossProcessCompatibleLock$")
	command.Env = append(os.Environ(), helper+"="+manager.Root)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("cross-process lock: %v\n%s", err, output)
	}
}

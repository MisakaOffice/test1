package factorynative

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestWindowsPendingCannotBeOverwritten(t *testing.T) {
	dir := t.TempDir()
	first := PendingWindowsInstanceBoot{InstanceID: strings.Repeat("a", 32), Token: strings.Repeat("b", 32), FirmwareEntry: "Boot0001", Mode: "restore"}
	if err := writePendingWindowsBoot(dir, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.InstanceID = strings.Repeat("c", 32)
	if err := writePendingWindowsBoot(dir, second); err == nil {
		t.Error("overwrote another instance's pending return")
	}
	if got, err := readPendingWindowsBoot(dir); err != nil || got == nil || got.InstanceID != first.InstanceID {
		t.Fatal(got, err)
	}
}

func TestWindowsPendingRejectsUntrustedIDs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, pendingWindowsBootFile), []byte(`{"schemaVersion":1,"instanceId":"../other","token":"bogus","firmwareEntry":"Boot0001","mode":"restore"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPendingWindowsBoot(dir); err == nil {
		t.Fatal("accepted malformed receipt")
	}
}

func TestResetInstanceActiveLeafLeavesBackingDirectoryClean(t *testing.T) {
	dir := t.TempDir()
	if err := vhdx.Create(filepath.Join(dir, baseName), vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
		t.Fatal(err)
	}
	if err := resetInstanceActiveLeaf(t.Context(), dir, "V0"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if want := []string{activeName, baseName}; !slices.Equal(names, want) {
		t.Fatalf("backing directory entries = %v, want %v", names, want)
	}
}

func enrolledWindowsInstance(t *testing.T, catalog systemcatalog.Catalog) string {
	t.Helper()
	return enrollTestWindowsLayers(t, catalog, true)
}

func enrollTestWindowsLayers(t *testing.T, catalog systemcatalog.Catalog, withVersion bool) string {
	t.Helper()
	stage, dir, err := catalog.CreateStaging()
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, baseName)
	if err := vhdx.Create(base, vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
		t.Fatal(err)
	}
	parent, err := vhdx.Inspect(base)
	if err != nil {
		t.Fatal(err)
	}
	if withVersion {
		if err := vhdx.Create(filepath.Join(dir, imagebundle.V1Filename), vhdx.CreateOptions{
			VirtualDiskSize: parent.VirtualDiskSize, VirtualDiskID: parent.VirtualDiskID,
			Parent: &vhdx.ParentSpec{DataWriteGUID: parent.DataWriteGUID, RelativePath: `.\` + baseName},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := resetInstanceActiveLeaf(t.Context(), dir, "V0"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "instance.bcd"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	request := systemcatalog.Enrollment{StagingID: stage, Name: "Windows", Version: "1", OSType: "windows", LineageID: "test", DefaultSlot: "V0", V1Revision: 1}
	for role, name := range map[systemcatalog.Role]string{systemcatalog.RoleV0: baseName, systemcatalog.RoleV1: imagebundle.V1Filename, systemcatalog.RoleActive: activeName, systemcatalog.RoleBootConfig: "instance.bcd"} {
		if role == systemcatalog.RoleV1 && !withVersion {
			request.V1Revision = 0
			continue
		}
		if err := os.Chmod(filepath.Join(dir, name), 0600); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		request.Artifacts = append(request.Artifacts, systemcatalog.Artifact{Role: role, Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	instance, err := catalog.Enroll(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.WithBootDeployment(instance.InstanceID, func(_ string, _ systemcatalog.Instance, _ map[systemcatalog.Role]*os.File, reserve func() error) error {
		return reserve()
	}); err != nil {
		t.Fatal(err)
	}
	return instance.InstanceID
}

func TestWindowsSlotAndCrossInstanceReturn(t *testing.T) {
	dir := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(dir, "control"), BackingDir: filepath.Join(dir, "pool")}
	first, second := enrolledWindowsInstance(t, catalog), enrolledWindowsInstance(t, catalog)
	verify := func(_ string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(instance.DefaultSlot, files)
	}
	var original os.FileInfo
	token, err := catalog.BeginVerifiedInstanceBoot(first, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		original, _ = files[systemcatalog.RoleActive].Stat()
		_, err := verify(pool, instance, files)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	record := PendingWindowsInstanceBoot{InstanceID: first, Token: token, FirmwareEntry: "Boot0007", Mode: "restore"}
	if err := writePendingWindowsBoot(catalog.Dir, record); err != nil {
		t.Fatal(err)
	}
	if done, err := reconcileWindowsReturn(t.Context(), catalog, second); done || err != nil {
		t.Fatal("explicit filter consumed another instance's receipt", done, err)
	}
	if done, err := reconcileWindowsReturn(t.Context(), catalog, ""); !done || err != nil {
		t.Fatal("global reconciliation failed", done, err)
	}
	for _, slot := range []string{"V1", "V0"} {
		if err := selectWindowsSlot(t.Context(), catalog, second, slot, verify); err != nil {
			t.Fatal(err)
		}
		for id, expected := range map[string]string{first: "V0", second: slot} {
			err := catalog.WithBootFiles(id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
				if instance.DefaultSlot != expected {
					t.Fatalf("got %s, want %s", instance.DefaultSlot, expected)
				}
				if current, err := files[systemcatalog.RoleActive].Stat(); id == first && (err != nil || !os.SameFile(original, current)) {
					t.Fatal("registered leaf replaced", err)
				}
				_, err := verify(pool, instance, files)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
		t.Fatal(pending, err)
	}
}

func TestWindowsInvalidReturnCannotResetPersistentLeaf(t *testing.T) {
	dir := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(dir, "control"), BackingDir: filepath.Join(dir, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, _ systemcatalog.Instance, _ map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", nil
	}
	var leaf string
	token, err := catalog.BeginVerifiedInstanceBoot(id, func(_ string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		leaf = files[systemcatalog.RoleActive].Name()
		return verifyInstanceBootChain(instance.DefaultSlot, files)
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(leaf)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(leaf, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{vhdx.PayloadBlockZero}, int64(info.BATOffset)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	record := PendingWindowsInstanceBoot{InstanceID: id, Token: strings.Repeat("1", 32), FirmwareEntry: "Boot0007", Mode: "restore"}
	if err := writePendingWindowsBoot(catalog.Dir, record); err != nil {
		t.Fatal(err)
	}
	if done, err := reconcileWindowsReturn(t.Context(), catalog, ""); err == nil || done {
		t.Fatal("consumed invalid token")
	}
	if err := clearPendingWindowsBoot(catalog.Dir); err != nil {
		t.Fatal(err)
	}
	record.Token, record.Mode = token, "persist"
	if err := writePendingWindowsBoot(catalog.Dir, record); err != nil {
		t.Fatal(err)
	}
	if done, err := reconcileWindowsReturn(t.Context(), catalog, ""); err != nil || !done {
		t.Fatal(done, err)
	}
	if row, err := catalog.Inspect(id); err != nil || row.WindowsMode() != "persist" {
		t.Fatalf("legacy persistent session lost on return: %v, %v", row, err)
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "restore", verify); err == nil {
		t.Fatal("changed mode without resolving modified persistent disk")
	}
	if err := selectWindowsSlot(t.Context(), catalog, id, "V1", verify); err == nil {
		t.Fatal("discarded a persistent working layer")
	}
	if row, err := catalog.Inspect(id); err != nil || row.Busy || row.DefaultMode != "persist" || row.DefaultSlot != "V0" || row.BootState != "handoff-unverified" {
		t.Fatal(row, err)
	}
}

func TestWindowsForeignParentDoesNotConsumeReturn(t *testing.T) {
	for _, mode := range []string{"persist", "restore"} {
		t.Run(mode, func(t *testing.T) { rejectForeignWindowsParent(t, mode) })
	}
}

func rejectForeignWindowsParent(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(dir, "control"), BackingDir: filepath.Join(dir, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	var leaf string
	token, err := catalog.BeginVerifiedInstanceBoot(id, func(_ string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		leaf = files[systemcatalog.RoleActive].Name()
		return verifyInstanceBootChain(instance.DefaultSlot, files)
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	if err := vhdx.Create(filepath.Join(foreign, baseName), vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
		t.Fatal(err)
	}
	if err := resetInstanceActiveLeaf(t.Context(), foreign, "V0"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(foreign, activeName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leaf, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := writePendingWindowsBoot(catalog.Dir, PendingWindowsInstanceBoot{InstanceID: id, Token: token, FirmwareEntry: "Boot0007", Mode: mode}); err != nil {
		t.Fatal(err)
	}
	if done, err := reconcileWindowsReturn(t.Context(), catalog, ""); done || err == nil {
		t.Fatal("accepted a different parent with the same filename")
	}
	if row, err := catalog.Inspect(id); err != nil || row.Activity != systemcatalog.ActivityPendingBoot {
		t.Fatal("consumed the token before checking the actual chain", err)
	}
	if after, err := os.ReadFile(leaf); err != nil || sha256.Sum256(after) != sha256.Sum256(data) {
		t.Fatal("overwrote the foreign working disk", err)
	}
}

func TestWindowsInstancePendingReceiptAndActiveLeafReset(t *testing.T) {
	controlDir := t.TempDir()
	if got, err := readPendingWindowsBoot(controlDir); err != nil || got != nil {
		t.Fatalf("expected nil pending boot, got %+v %v", got, err)
	}
	want := PendingWindowsInstanceBoot{
		InstanceID:    "0123456789abcdef0123456789abcdef",
		Token:         "fedcba9876543210fedcba9876543210",
		FirmwareEntry: "Boot0007",
		Mode:          "restore",
	}
	if err := writePendingWindowsBoot(controlDir, want); err != nil {
		t.Fatal(err)
	}
	got, err := readPendingWindowsBoot(controlDir)
	if err != nil || got == nil || got.InstanceID != want.InstanceID || got.Token != want.Token || got.FirmwareEntry != want.FirmwareEntry || got.Mode != "restore" {
		t.Fatalf("readPendingWindowsBoot mismatch: %+v %v", got, err)
	}
	if err := clearPendingWindowsBoot(controlDir); err != nil {
		t.Fatal(err)
	}
	if after, err := readPendingWindowsBoot(controlDir); err != nil || after != nil {
		t.Fatalf("expected cleared pending boot, got %+v %v", after, err)
	}

	// Build a standalone V0 base.vhdx + V1 v1.vhdx + active.vhdx and test reset + return verifier across V0 and V1!
	instDir := t.TempDir()
	basePath := filepath.Join(instDir, baseName)
	v1Path := filepath.Join(instDir, imagebundle.V1Filename)
	activePath := filepath.Join(instDir, activeName)

	if err := vhdx.Create(basePath, vhdx.CreateOptions{
		VirtualDiskSize:    64 << 20,
		BlockSize:          32 << 20,
		LogicalSectorSize:  512,
		PhysicalSectorSize: 4096,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := vhdx.CreateDifferencing(basePath, v1Path, vhdx.DiffOptions{}); err != nil {
		t.Fatal(err)
	}

	// Reset active leaf to V0 and verify returned active VHDX passes V0 check and rejects V1 mismatch!
	if err := resetInstanceActiveLeaf(t.Context(), instDir, "V0"); err != nil {
		t.Fatal(err)
	}
	checkActive := func(slot string) error {
		f, err := os.Open(activePath)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return verifyReturnedActiveVHDX(slot)(io.NewSectionReader(f, 0, info.Size()))
	}
	if err := checkActive("V0"); err != nil {
		t.Fatalf("expected V0 active leaf to pass: %v", err)
	}
	if err := checkActive("V1"); err == nil {
		t.Fatal("expected V0 active leaf to fail V1 parent check")
	}

	// Switch slot to V1, reset active leaf to V1, verify V1 passes and V0 fails!
	before, err := os.Stat(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := resetInstanceActiveLeaf(t.Context(), instDir, "V1"); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(activePath); err != nil || !os.SameFile(before, after) {
		t.Fatal("reset replaced the catalog's registered file identity", err)
	}
	if err := checkActive("V1"); err != nil {
		t.Fatalf("expected V1 active leaf to pass: %v", err)
	}
	if err := checkActive("V0"); err == nil {
		t.Fatal("expected V1 active leaf to fail V0 parent check")
	}
}

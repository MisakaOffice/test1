package factorynative

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
	metadata "clouddesktop/shared/vhdx"
)

func TestInstanceBootChainPreflight(t *testing.T) {
	for _, test := range []struct{ name, slot, fallback, activeParent, want string }{
		{"base", "V0", "", baseName, ""},
		{"published", "V1", "", imagebundle.V1Filename, ""},
		{"wrong-slot", "V1", "", baseName, "active.vhdx"},
		{"factory-fallback", "V1", `W:\CloudOS\Boot\base.vhdx`, imagebundle.V1Filename, imagebundle.V1Filename},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			base := filepath.Join(dir, baseName)
			if err := vhdx.Create(base, vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
				t.Fatal(err)
			}
			files := map[systemcatalog.Role]*os.File{}
			open := func(role systemcatalog.Role, name string) {
				file, err := os.Open(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { file.Close() })
				files[role] = file
			}
			child := func(name, parent, fallback string) {
				info, err := vhdx.Inspect(filepath.Join(dir, parent))
				if err != nil {
					t.Fatal(err)
				}
				err = vhdx.Create(filepath.Join(dir, name), vhdx.CreateOptions{VirtualDiskSize: info.VirtualDiskSize, VirtualDiskID: info.VirtualDiskID, LogicalSectorSize: info.LogicalSectorSize, PhysicalSectorSize: info.PhysicalSectorSize, Parent: &vhdx.ParentSpec{RelativePath: `.\` + parent, DataWriteGUID: info.DataWriteGUID, AbsoluteWin32Path: fallback}})
				if err != nil {
					t.Fatal(err)
				}
			}
			open(systemcatalog.RoleV0, baseName)
			if test.slot == "V1" {
				child(imagebundle.V1Filename, baseName, test.fallback)
				open(systemcatalog.RoleV1, imagebundle.V1Filename)
			}
			child(activeName, test.activeParent, "")
			open(systemcatalog.RoleActive, activeName)
			err := verifyInstanceBootChain(test.slot, files)
			if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, expected %q", err, test.want)
			}
		})
	}
}

func markPendingVHDXLog(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	logID := [16]byte{0x42, 0x19, 0x7c, 0x3d, 0x8b, 0x0e, 0x4e, 0x61, 0x9f, 0x0a, 0x5b, 0x2c, 0x8d, 0x4e, 0x1a, 0x37}
	for _, offset := range []int64{64 << 10, 128 << 10} {
		header := make([]byte, 4096)
		if _, err := file.ReadAt(header, offset); err != nil {
			t.Fatal(err)
		}
		copy(header[48:64], logID[:])
		le.PutUint32(header[4:8], metadata.ChecksumAt(header, 4))
		if _, err := file.WriteAt(header, offset); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceBootChainAllowsPendingActiveLog(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, baseName)
	if err := vhdx.Create(base, vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
		t.Fatal(err)
	}
	baseInfo, err := vhdx.Inspect(base)
	if err != nil {
		t.Fatal(err)
	}
	createChild := func(name, parent string) {
		info, err := vhdx.Inspect(filepath.Join(dir, parent))
		if err != nil {
			t.Fatal(err)
		}
		err = vhdx.Create(filepath.Join(dir, name), vhdx.CreateOptions{
			VirtualDiskSize: info.VirtualDiskSize, VirtualDiskID: info.VirtualDiskID,
			LogicalSectorSize: info.LogicalSectorSize, PhysicalSectorSize: info.PhysicalSectorSize,
			Parent: &vhdx.ParentSpec{RelativePath: `.\` + parent, DataWriteGUID: info.DataWriteGUID},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if baseInfo.HasPendingLog() {
		t.Fatal("fresh base unexpectedly has a pending log")
	}
	createChild(imagebundle.V1Filename, baseName)
	createChild(activeName, imagebundle.V1Filename)

	open := func(names map[systemcatalog.Role]string) map[systemcatalog.Role]*os.File {
		files := map[systemcatalog.Role]*os.File{}
		for role, name := range names {
			file, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { file.Close() })
			files[role] = file
		}
		return files
	}

	markPendingVHDXLog(t, filepath.Join(dir, activeName))
	if err := verifyInstanceBootChain("V1", open(map[systemcatalog.Role]string{
		systemcatalog.RoleV0: baseName, systemcatalog.RoleV1: imagebundle.V1Filename, systemcatalog.RoleActive: activeName,
	})); err != nil {
		t.Fatalf("active leaf with pending VHDX log must be accepted for boot: %v", err)
	}

	markPendingVHDXLog(t, filepath.Join(dir, imagebundle.V1Filename))
	if err := verifyInstanceBootChain("V1", open(map[systemcatalog.Role]string{
		systemcatalog.RoleV0: baseName, systemcatalog.RoleV1: imagebundle.V1Filename, systemcatalog.RoleActive: activeName,
	})); err == nil || !strings.Contains(err.Error(), "未回放") {
		t.Fatalf("V1 restore point with pending log must still be rejected, got %v", err)
	}
}

func TestInstanceBootFilesRejectUnpublishedOrSharedBacking(t *testing.T) {
	for _, test := range []struct {
		instance systemcatalog.Instance
		want     string
	}{
		{systemcatalog.Instance{Artifacts: []systemcatalog.Artifact{{Role: systemcatalog.RoleDraft}}}, "更新草稿"},
		{systemcatalog.Instance{DependsOn: []string{"other"}}, "依赖其他实例"},
	} {
		instance := test.instance
		instance.OSType, instance.InstanceID = "windows", "selected"
		err := verifyInstanceBootFiles(InstanceBCDTarget{InstanceID: "selected"}, instance, nil)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("expected %s before accessing files, got %v", test.want, err)
		}
	}
}

func TestInstanceBootFilesRequireRecordedBCDForSelectedInstance(t *testing.T) {
	path := os.Getenv("FACTORY_TEST_INSTANCE_BCD")
	if path == "" {
		t.Skip("set FACTORY_TEST_INSTANCE_BCD to a verified cold-boot template")
	}
	template, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	template, registered := migratedBCDFixture(t, template)
	target := InstanceBCDTarget{PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32), DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache}
	dir := t.TempDir()
	base := filepath.Join(dir, baseName)
	if err := vhdx.Create(base, vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(base)
	if err != nil {
		t.Fatal(err)
	}
	manifest := imagebundle.Manifest{DefaultSlot: imagebundle.SlotV0, V0: imagebundle.Member{VirtualSize: int64(info.VirtualDiskSize), VirtualDiskID: info.VirtualDiskID.String(), DataWriteGUID: info.DataWriteGUID.String()}}
	artifacts, err := writeInstanceAssets(t.Context(), dir, manifest, target, template)
	if err != nil {
		t.Fatal(err)
	}
	instance := systemcatalog.Instance{InstanceID: target.InstanceID, OSType: "windows", DefaultSlot: "V0", Artifacts: append(artifacts, systemcatalog.Artifact{Name: baseName, Role: systemcatalog.RoleV0})}
	files := map[systemcatalog.Role]*os.File{}
	for _, asset := range instance.Artifacts {
		file, err := os.Open(filepath.Join(dir, asset.Name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		files[asset.Role] = file
	}
	if err := verifyInstanceBootFiles(target, instance, files); err != nil {
		t.Fatal(err)
	}
	t.Run("ESP copies", func(t *testing.T) {
		path := os.Getenv("FACTORY_TEST_EFI")
		if path == "" {
			t.Skip("set FACTORY_TEST_EFI to an exported Microsoft EFI loader")
		}
		manager, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		bcd, err := os.ReadFile(filepath.Join(dir, "instance.bcd"))
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyInstanceESPCopies(manager, manager, bcd, target, instance); err != nil {
			t.Fatal(err)
		}
		if err := verifyInstanceESPCopies(manager, manager[:len(manager)-1], bcd, target, instance); err == nil {
			t.Fatal("accepted different EFI")
		}
		if err := verifyInstanceESPCopies(manager, manager, template, target, instance); err == nil {
			t.Fatal("accepted factory BCD")
		}
	})
	wrongTarget := target
	wrongTarget.PoolID = strings.Repeat("c", 32)
	if err := verifyInstanceBootFiles(wrongTarget, instance, files); err == nil || !strings.Contains(err.Error(), "绑定") {
		t.Fatalf("accepted wrong pool: %v", err)
	}
	for index := range instance.Artifacts {
		if instance.Artifacts[index].Role == systemcatalog.RoleBootConfig {
			instance.Artifacts[index].SHA256 = fmt.Sprintf("%x", sha256.Sum256(template))
		}
	}
	if err := verifyInstanceBootFiles(target, instance, files); err == nil || !strings.Contains(err.Error(), "摘要") {
		t.Fatalf("accepted wrong digest: %v", err)
	}
}

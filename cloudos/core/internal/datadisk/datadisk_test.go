package datadisk

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestSharedUserDataBudgetAndLocation(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "CloudOS", "UserData")
	store := Store{RegistryDir: filepath.Join(base, "registry"), LinuxDataDir: data, WindowsDataDir: data}
	disk, err := store.Create(t.Context(), "Windows", "windows", MinCapacityBytes, 128*MiB)
	if err != nil {
		t.Fatal(err)
	}
	_, backing, err := store.Get(disk.DiskID)
	if err != nil || backing != filepath.Join(data, disk.DiskID+".vhdx") {
		t.Fatalf("backing = %q: %v", backing, err)
	}
	if _, err := store.Create(t.Context(), "Linux", "linux", MinCapacityBytes, 96*MiB); !errors.Is(err, ErrInsufficientSpace) {
		t.Fatalf("ignored existing commitments on shared WINCACHE: %v", err)
	}
}

func TestUserDataRefusesRedirectedParent(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "CloudOS")); err != nil {
		t.Skip(err)
	}
	store := Store{RegistryDir: filepath.Join(base, "registry"), WindowsDataDir: filepath.Join(base, "CloudOS", "UserData")}
	if _, err := store.Create(t.Context(), "Windows", "windows", MinCapacityBytes, 128*MiB); err == nil {
		t.Fatal("created personal disk through a redirected cache parent")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("changed unrelated directory: %v, %v", entries, err)
	}
}

func TestPersonalDataDiskOnDemandCrossOSIsolationAndDeleteSafety(t *testing.T) {
	base := t.TempDir()
	linuxPoolDir := filepath.Join(base, "p3-linux")
	if err := os.MkdirAll(linuxPoolDir, 0700); err != nil {
		t.Fatal(err)
	}
	ddStore := Store{
		RegistryDir:    filepath.Join(base, "p3-datadisk-reg"),
		LinuxDataDir:   filepath.Join(base, "p3-userdata"),
		WindowsDataDir: filepath.Join(base, "p4-userdata"),
		ReserveBytes:   128 * MiB,
	}

	// 1. Before creation: nothing exists or is loaded.
	initial, err := ddStore.List()
	if err != nil || len(initial) != 0 {
		t.Fatalf("expected empty store before on-demand creation: %+v %v", initial, err)
	}

	// 2. Seed a Linux instance in linuxstore and a Windows instance in systemcatalog.
	linuxRoot, err := os.OpenRoot(linuxPoolDir)
	if err != nil {
		t.Fatal(err)
	}
	defer linuxRoot.Close()
	var bundle bytes.Buffer
	var inputs []linuxbundle.Input
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		body := []byte(strings.Repeat(kind, 64))
		inputs = append(inputs, linuxbundle.Input{Slot: "V0", Kind: kind, Size: int64(len(body)), Reader: bytes.NewReader(body)})
	}
	info, err := linuxbundle.Pack(t.Context(), &bundle, linuxbundle.QCOW2, linuxbundle.Release{
		SystemID:  "ubuntu",
		LineageID: strings.Repeat("b", 32),
		Revision:  1,
	}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	linuxInst, err := linuxstore.Import(t.Context(), linuxRoot, "45e16bcb-3333-4111-9a11-100000000001", "45e16bcb-3333-4111-9a11-100000000002", "Ubuntu A", bytes.NewReader(bundle.Bytes()), int64(bundle.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	linuxInst2, err := linuxstore.Import(t.Context(), linuxRoot, "45e16bcb-3333-4111-9a11-100000000001", "45e16bcb-3333-4111-9a11-100000000002", "Ubuntu B", bytes.NewReader(bundle.Bytes()), int64(bundle.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if linuxInst.DataDiskID != "" {
		t.Fatal("new Linux instance must not auto-attach a data disk")
	}

	cat := systemcatalog.Catalog{Dir: filepath.Join(base, "wincat")}
	winID := strings.Repeat("d", 32)

	// 3. Low space refusal (respecting ReserveBytes).
	if _, err := ddStore.Create(t.Context(), "TooLarge", "linux", 64*MiB, 160*MiB); !errors.Is(err, ErrInsufficientSpace) {
		t.Fatalf("expected ErrInsufficientSpace, got %v", err)
	}

	// 4. Create one Linux ext4 personal disk and one Windows VHDX personal disk.
	lnxDisk, err := ddStore.Create(t.Context(), "Linux 个人数据", "linux", 64*MiB, 512*MiB)
	if err != nil || lnxDisk.BoundInstanceID != "" || lnxDisk.Format != "ext4" {
		t.Fatalf("Create Linux data disk failed: %+v %v", lnxDisk, err)
	}
	winDisk, err := ddStore.Create(t.Context(), "Windows 个人数据", "windows", 64*MiB, 512*MiB)
	if err != nil || winDisk.BoundInstanceID != "" || winDisk.Format != "vhdx" {
		t.Fatalf("Create Windows data disk failed: %+v %v", winDisk, err)
	}
	_, winBacking, err := ddStore.Get(winDisk.DiskID)
	if err != nil {
		t.Fatal(err)
	}
	if vInfo, err := vhdx.Inspect(winBacking); err != nil || vInfo.VirtualDiskSize != uint64(64*MiB) || vInfo.HasParent {
		t.Fatalf("Windows personal disk is not a standalone dynamic VHDX: %+v %v", vInfo, err)
	}

	// 5. Cross-OS sharing MUST be refused!
	if _, err := ddStore.Bind(winDisk.DiskID, linuxInst.InstanceID, "linux", nil); !errors.Is(err, ErrCrossOSShare) {
		t.Fatalf("expected ErrCrossOSShare binding Windows VHDX to Linux, got %v", err)
	}
	if _, err := ddStore.Bind(lnxDisk.DiskID, winID, "windows", nil); !errors.Is(err, ErrCrossOSShare) {
		t.Fatalf("expected ErrCrossOSShare binding Linux ext4 to Windows, got %v", err)
	}

	// 6. Explicit binding to Ubuntu A succeeds, and double-binding to Ubuntu B is refused!
	bound, err := ddStore.Bind(lnxDisk.DiskID, linuxInst.InstanceID, "linux", func(did string) error {
		_, err := linuxstore.SetDataDisk(linuxRoot, linuxInst.InstanceID, did)
		return err
	})
	if err != nil || bound.BoundInstanceID != linuxInst.InstanceID {
		t.Fatalf("Bind failed: %+v %v", bound, err)
	}
	updatedRow, err := linuxstore.Get(linuxRoot, linuxInst.InstanceID)
	if err != nil || updatedRow.DataDiskID != lnxDisk.DiskID {
		t.Fatalf("instance receipt missing DataDiskID: %+v %v", updatedRow, err)
	}
	if _, err := ddStore.Bind(lnxDisk.DiskID, linuxInst2.InstanceID, "linux", nil); !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("expected ErrAlreadyBound sharing writable disk with 2nd instance, got %v", err)
	}

	// Write a user marker inside the personal data disk file to prove deleting the OS instance preserves user data!
	_, lnxBacking, err := ddStore.Get(lnxDisk.DiskID)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(lnxBacking, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	const userPayloadOffset = 4096
	const userPayload = "USER-PERSONAL-HOMEWORK-SURVIVES-OS-DELETE"
	if _, err := f.WriteAt([]byte(userPayload), userPayloadOffset); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	// 7. Delete Ubuntu A + ReleaseInstanceBindings -> Ubuntu A is deleted, Ubuntu B untouched, Personal Data Disk & user data 100% preserved!
	if err := linuxstore.Delete(linuxRoot, linuxInst.InstanceID); err != nil {
		t.Fatal(err)
	}
	if err := ddStore.ReleaseInstanceBindings(linuxInst.InstanceID); err != nil {
		t.Fatal(err)
	}
	afterDelDisk, afterPath, err := ddStore.Get(lnxDisk.DiskID)
	if err != nil || afterDelDisk.BoundInstanceID != "" {
		t.Fatalf("personal disk damaged or still bound after OS delete: %+v %v", afterDelDisk, err)
	}
	buf := make([]byte, len(userPayload))
	rf, err := os.Open(afterPath)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := rf.ReadAt(buf, userPayloadOffset)
	rf.Close()
	if readErr != nil || string(buf) != userPayload {
		t.Fatalf("personal data disk user payload altered by OS delete: %q %v", buf, readErr)
	}
	// Now the preserved unbound personal disk can be explicitly bound to Ubuntu B!
	rebound, err := ddStore.Bind(lnxDisk.DiskID, linuxInst2.InstanceID, "linux", func(did string) error {
		_, err := linuxstore.SetDataDisk(linuxRoot, linuxInst2.InstanceID, did)
		return err
	})
	if err != nil || rebound.BoundInstanceID != linuxInst2.InstanceID {
		t.Fatalf("rebind to Ubuntu B failed: %+v %v", rebound, err)
	}
	_ = cat
}

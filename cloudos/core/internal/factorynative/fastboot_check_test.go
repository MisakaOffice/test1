package factorynative

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestFastbootTenOfflineRestoreCycles(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	if err := selectWindowsSlot(t.Context(), catalog, id, "V1", verify); err != nil {
		t.Fatal(err)
	}
	personal := filepath.Join(root, "personal.vhdx")
	if err := vhdx.Create(personal, vhdx.CreateOptions{VirtualDiskSize: 16 * mib}); err != nil {
		t.Fatal(err)
	}
	checksum := func(path string) [32]byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(data)
	}
	dataHash := checksum(personal)
	var original os.FileInfo
	for round := 1; round <= 10; round++ {
		var leaf string
		token, err := catalog.BeginVerifiedInstanceBoot(id, func(pool string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			if _, err := verify(pool, row, files); err != nil {
				return err
			}
			file := files[systemcatalog.RoleActive]
			leaf = file.Name()
			return requireEmptyWindowsLeaf(file)
		})
		if err != nil {
			t.Fatal(round, err)
		}
		pending := PendingWindowsInstanceBoot{InstanceID: id, Token: token, FirmwareEntry: "Boot0007", Mode: "restore"}
		if err := writePendingWindowsBoot(catalog.Dir, pending); err != nil {
			t.Fatal(err)
		}
		parent, err := vhdx.Inspect(filepath.Join(filepath.Dir(leaf), imagebundle.V1Filename))
		if err != nil {
			t.Fatal(err)
		}
		if round == 1 {
			original, err = os.Stat(leaf)
			if err != nil {
				t.Fatal(err)
			}
		}
		file, err := os.OpenFile(leaf, os.O_TRUNC|os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		opts := vhdx.CreateOptions{VirtualDiskSize: parent.VirtualDiskSize, VirtualDiskID: parent.VirtualDiskID, BlockSize: mib,
			LogicalSectorSize: parent.LogicalSectorSize, PhysicalSectorSize: parent.PhysicalSectorSize,
			Parent: &vhdx.ParentSpec{DataWriteGUID: parent.DataWriteGUID, RelativePath: `.\` + imagebundle.V1Filename}}
		mark := fmt.Sprintf("cloudos-round-%02d", round)
		err = vhdx.WriteDifferencing(t.Context(), file, opts, slices.Values([]uint64{0}), func(_ uint64, data []byte) (bool, error) {
			copy(data, mark)
			return true, nil
		})
		if closeErr := file.Close(); err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		check := func(want string) {
			t.Helper()
			var image *diskImage
			for _, name := range []string{baseName, imagebundle.V1Filename, activeName} {
				disk, err := os.Open(filepath.Join(filepath.Dir(leaf), name))
				if err != nil {
					t.Fatal(err)
				}
				defer disk.Close()
				stat, err := disk.Stat()
				if err != nil || name == activeName && !os.SameFile(stat, original) {
					t.Fatal("changed active identity", err)
				}
				info, err := readEnvelope(disk, stat.Size())
				if err != nil {
					t.Fatal(err)
				}
				image, err = loadDiskImage(disk, info, image, false)
				if err != nil {
					t.Fatal(err)
				}
			}
			data := make([]byte, len(mark))
			if _, err := image.ReadAt(data, 0); err != nil || string(data) != want {
				t.Fatalf("round %d: read %q, want %q: %v", round, data, want, err)
			}
		}
		check(mark)
		if ok, err := reconcileWindowsReturn(t.Context(), catalog, id); !ok || err != nil {
			t.Fatal(round, err)
		}
		check(strings.Repeat("\x00", len(mark)))
		if checksum(personal) != dataHash {
			t.Fatal("personal disk changed", round)
		}
		t.Logf("round %d: marker removed and personal disk unchanged", round)
	}
	if _, err := checkFastbootPool(t.Context(), catalog, id, 20<<30, verify); err != nil {
		t.Fatal("final chain verification", err)
	}
}

func TestFastbootCheckNeverArmsOrResets(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	var leaf string
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		leaf = files[systemcatalog.RoleActive].Name()
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	ctx := t.Context()
	for _, slot := range []string{"V0", "V1"} {
		if err := selectWindowsSlot(ctx, catalog, id, slot, verify); err != nil {
			t.Fatal(err)
		}
		report, err := checkFastbootPool(ctx, catalog, id, 20<<30, verify)
		if err != nil || report.Slot != slot || report.InstanceID != id || report.VerifiedBytes == 0 || report.VirtualBytes != 16*mib || report.RequiredBytes <= 16<<30 {
			t.Fatalf("unexpected preflight: %+v %v", report, err)
		}
		low, err := checkFastbootPool(ctx, catalog, id, report.RequiredBytes-1, verify)
		if err == nil || low.ShortfallBytes != 1 {
			t.Fatalf("low space: %+v %v", low, err)
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := checkFastbootPool(stopped, catalog, id, 20<<30, verify); err == nil {
		t.Fatal("ignored cancellation")
	}
	receipt := PendingWindowsInstanceBoot{InstanceID: id, Token: strings.Repeat("a", 32), FirmwareEntry: "Boot0007", Mode: "restore"}
	if err := writePendingWindowsBoot(catalog.Dir, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := checkFastbootPool(ctx, catalog, id, 20<<30, verify); err == nil {
		t.Fatal("ignored unresolved receipt")
	}
	if record, err := readPendingWindowsBoot(catalog.Dir); err != nil || record == nil || record.Token != receipt.Token {
		t.Fatal("preflight consumed a receipt", err)
	}
	if err := clearPendingWindowsBoot(catalog.Dir); err != nil {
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
	defer file.Close()
	if _, err := file.WriteAt([]byte{vhdx.PayloadBlockZero}, int64(info.BATOffset)); err != nil {
		t.Fatal(err)
	}
	if _, err := checkFastbootPool(ctx, catalog, id, 20<<30, verify); err == nil {
		t.Fatal("accepted modified work disk")
	}
	var mark [1]byte
	if _, err := file.ReadAt(mark[:], int64(info.BATOffset)); err != nil || mark[0] != vhdx.PayloadBlockZero {
		t.Fatal("preflight reset modified work disk", err)
	}
}

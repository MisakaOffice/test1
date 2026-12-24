package factorynative

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestWindowsPersistentResolution(t *testing.T) {
	root := t.TempDir()
	pool := filepath.Join(root, "pool")
	if fixture := os.Getenv("CLOUDOS_TEST_WIN_RESOLVE_POOL"); fixture != "" {
		resolved, err := filepath.EvalSymlinks(fixture)
		if err != nil || !filepath.IsAbs(fixture) || resolved != fixture {
			t.Fatal("expected a private absolute test directory", err)
		}
		pool, err = os.MkdirTemp(fixture, "win-resolve-")
		if err != nil || filepath.Dir(pool) != fixture {
			t.Fatal("cannot create isolated test pool", err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(pool); err != nil {
				t.Error(err)
			}
		})
	}
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: pool}
	id, sibling := enrollTestWindowsLayers(t, catalog, false), enrolledWindowsInstance(t, catalog)
	ctx := t.Context()
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	inspect := func(id string) systemcatalog.System {
		t.Helper()
		row, err := catalog.Inspect(id)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	other, first := inspect(sibling), inspect(id)
	request := func() systemcatalog.WindowsResolution {
		row := inspect(id)
		return systemcatalog.WindowsResolution{InstanceID: id, Action: "save", Slot: row.DefaultSlot, Revision: row.V1Revision, ActiveID: row.ActiveID}
	}
	space := func(uint64) error { return nil }
	clean := func(*diskImage) error { return nil }
	var last systemcatalog.WindowsResolution
	for index, action := range []string{"save", "save", "discard"} {
		if err := selectWindowsMode(ctx, catalog, id, "persist", verify); err != nil {
			t.Fatal(err)
		}
		before := request()
		var leaf string
		if err := catalog.WithBootFiles(id, func(_ string, _ systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			leaf = files[systemcatalog.RoleActive].Name()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareInstanceBoot(ctx, catalog, id, "persist", verify, nil, nil); err != nil {
			t.Fatal(err)
		}
		parentName := baseName
		if index > 0 {
			parentName = imagebundle.V1Filename
		}
		parent, err := vhdx.Inspect(filepath.Join(filepath.Dir(leaf), parentName))
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(leaf, os.O_TRUNC|os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		opts := vhdx.CreateOptions{VirtualDiskSize: parent.VirtualDiskSize, VirtualDiskID: parent.VirtualDiskID, BlockSize: mib,
			LogicalSectorSize: parent.LogicalSectorSize, PhysicalSectorSize: parent.PhysicalSectorSize,
			Parent: &vhdx.ParentSpec{DataWriteGUID: parent.DataWriteGUID, RelativePath: `.\` + parentName}}
		err = vhdx.WriteDifferencing(ctx, file, opts, slices.Values([]uint64{uint64(index)}), func(_ uint64, data []byte) (bool, error) {
			data[0] = byte(index + 1)
			return true, nil
		})
		if err := errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
		if done, err := reconcileWindowsReturn(ctx, catalog, id); !done || err != nil {
			t.Fatal(done, err)
		}
		current := request()
		current.Action = action
		before.Action = "discard"
		if _, err := resolveWindowsMode(ctx, catalog, before, verify, space, clean); err == nil {
			t.Fatal("stale discard destroyed later changes")
		}
		if action == "save" {
			if _, err := resolveWindowsMode(ctx, catalog, current, verify, func(uint64) error { return syscall.ENOSPC }, clean); !errors.Is(err, syscall.ENOSPC) {
				t.Fatal("space check", err)
			}
			if _, err := resolveWindowsMode(ctx, catalog, current, verify, space, func(*diskImage) error { return errors.New("dirty") }); err == nil || request() != current {
				t.Fatal("dirty volume changed the original layer", err)
			}
		}
		result, err := resolveWindowsMode(ctx, catalog, current, verify, space, clean)
		if err != nil || result.WindowsMode() != "restore" || result.V1Revision != uint64(min(index+1, 2)) || result.V0SHA256 != first.V0SHA256 || result.DefaultSlot != "V1" {
			t.Fatal(index, result, err)
		}
		if _, err := resolveWindowsMode(ctx, catalog, current, verify, space, clean); err == nil || inspect(id).V1Revision != result.V1Revision {
			t.Fatal("replayed resolution changed revision")
		}
		last = current
		err = catalog.WithBootFiles(id, func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			if err := requireEmptyWindowsLeaf(files[systemcatalog.RoleActive]); err != nil {
				return err
			}
			layers, leaf, err := instanceVersionSources(row, files)
			if err != nil {
				return err
			}
			_, image, _, err := compositionChain(ctx, layers, leaf)
			if err != nil {
				return err
			}
			for block := 0; block < 3; block++ {
				var marker [1]byte
				want := byte(0)
				if block <= index && block < 2 {
					want = byte(block + 1)
				}
				if _, err := image.ReadAt(marker[:], int64(block*mib)); err != nil || marker[0] != want {
					t.Fatalf("%d block %d: got %d want %d: %v", index, block, marker[0], want, err)
				}
			}
			return nil
		})
		if err != nil || !reflect.DeepEqual(other, inspect(sibling)) {
			t.Fatal("unexpected change", err)
		}
	}
	if err := selectWindowsMode(ctx, catalog, id, "persist", verify); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveWindowsMode(ctx, catalog, last, verify, space, clean); err == nil {
		t.Fatal("discard replayed against new session")
	}
	if err := selectWindowsMode(ctx, catalog, sibling, "persist", verify); err != nil {
		t.Fatal(err)
	}
	id = sibling
	if _, err := resolveWindowsMode(ctx, catalog, request(), verify, space, clean); err == nil {
		t.Fatal("overwrote existing V1 from V0 branch")
	}
}

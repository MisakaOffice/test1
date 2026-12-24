package landist

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestSyntheticVHDXFixture(t *testing.T) {
	fixture := newFixture(t)
	for _, path := range fixture.revisions {
		if err := vhdx.VerifyChild(fixture.base, path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	previous := []byte(nil)
	for _, path := range fixture.revisions {
		data, err := os.ReadFile(path)
		if err != nil || bytes.Equal(data, previous) || len(data) > 16*vhdx.MiB || !bytes.Contains(data, []byte("CLOUDOS LAN SYNTHETIC FIXTURE")) {
			t.Fatalf("unexpected synthetic VHDX contents in %s (%d bytes): %v", filepath.Base(path), len(data), err)
		}
		previous = data
	}
}

type imageFixture struct {
	base      string
	revisions [3]string
}

func newFixture(t *testing.T) imageFixture {
	t.Helper()
	dir := t.TempDir()
	fixture := imageFixture{
		base:      filepath.Join(dir, "base.vhdx"),
		revisions: [3]string{filepath.Join(dir, "r1.vhdx"), filepath.Join(dir, "r2.vhdx"), filepath.Join(dir, "r3.vhdx")},
	}
	options := vhdx.CreateOptions{VirtualDiskSize: 8 * vhdx.MiB, BlockSize: vhdx.MiB, Creator: "CloudOS LAN synthetic fixture"}
	if err := vhdx.Create(fixture.base, options); err != nil {
		t.Fatal(err)
	}
	base := inspectFixture(t, fixture.base)
	options.VirtualDiskID = base.VirtualDiskID
	options.Parent = &vhdx.ParentSpec{DataWriteGUID: base.DataWriteGUID, RelativePath: `.\base.vhdx`}
	for revision, path := range fixture.revisions {
		writeRevision(t, path, options, revision+1)
	}
	return fixture
}

func writeRevision(t *testing.T, path string, options vhdx.CreateOptions, revision int) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	indices := []uint64{0, 1, 2, 3, 4, 5}
	if revision >= 2 {
		indices = []uint64{0, 1, 2, 4, 5, 6}
	}
	err = vhdx.WriteDifferencing(t.Context(), file, options, slices.Values(indices), func(index uint64, data []byte) (bool, error) {
		if revision == 3 && index == 5 {
			return true, nil
		}
		seed := int64(index) + 77
		if index == 2 && revision >= 2 {
			seed += 42
		}
		_, _ = rand.New(rand.NewSource(seed)).Read(data)
		if index == 0 {
			copy(data, "CLOUDOS LAN SYNTHETIC FIXTURE")
		}
		return true, nil
	})
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatalf("write synthetic VHDX: %v, close: %v", err, closeErr)
	}
}

func inspectFixture(t *testing.T, path string) *vhdx.Info {
	t.Helper()
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestComposeVersionFlattensOnlyChangedRanges(t *testing.T) {
	dir, layers, leaf, meters := versionChainFixture(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	basePath := filepath.Join(dir, baseName)
	baseData, baseInfo := readVersionFixture(t, basePath)
	const name = "version-7.vhdx"
	var required uint64
	info, err := composeVersion(t.Context(), root, name, layers, leaf, func(bytes uint64) error {
		required = bytes
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("output exists before space preflight")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if required != 8*mib || info.FileSize != 6*mib || !info.HasParent || len(info.Parent.Entries) != 2 ||
		info.Parent.Entries[vhdx.ParentKeyRelativePath] != `.\base.vhdx` {
		t.Fatalf("unexpected output: bytes=%d, info=%+v", required, info)
	}
	if guid, err := info.Parent.Linkage(); err != nil || guid != baseInfo.DataWriteGUID || info.VirtualDiskID != baseInfo.VirtualDiskID {
		t.Fatalf("output not directly linked to V0: %s, %v", guid, err)
	}
	for index, meter := range meters {
		if meter.bytes <= 0 || meter.bytes >= 6*mib {
			t.Fatalf("unbounded source reads on %d: %d bytes", index, meter.bytes)
		}
	}
	data, _ := readVersionFixture(t, filepath.Join(dir, name))
	for index, state := range []uint64{6, 6, 2, 2, 0, 0} {
		if got := le.Uint64(data[info.BATOffset+uint64(index)*8:]) & 7; got != state {
			t.Fatalf("BAT[%d]=%d, want %d", index, got, state)
		}
	}
	_, composed, _, err := readVersionChain(t.Context(), layers[:1], nil, versionSource{name, chainSource{bytes.NewReader(data), int64(len(data))}})
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{'b'}, 6*mib)
	copy(want, bytes.Repeat([]byte{'1'}, mib))
	copy(want[512:], bytes.Repeat([]byte{'2'}, 512))
	copy(want[mib:], bytes.Repeat([]byte{'a'}, mib))
	clear(want[2*mib : 4*mib])
	for offset := 0; offset < len(want); offset += 512 {
		var actual [512]byte
		if err := readAt(composed, actual[:], uint64(offset)); err != nil || !bytes.Equal(actual[:], want[offset:offset+512]) {
			t.Fatalf("sector %d differs from independently built expected image: %v", offset/512, err)
		}
	}
	if after, err := os.ReadFile(basePath); err != nil || !bytes.Equal(after, baseData) {
		t.Fatalf("V0 was modified: %v", err)
	}
}

func TestComposeVersionPreflightAndCancellationLeaveNoOutput(t *testing.T) {
	dir, layers, leaf, _ := versionChainFixture(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "version-7.vhdx"
	if _, err := composeVersion(t.Context(), root, name, layers, leaf, func(uint64) error { return syscall.ENOSPC }); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("space error lost: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	leaf.Source.Reader = cancelComposeReader{leaf.Source.Reader, cancel}
	if _, err := composeVersion(ctx, root, name, layers, leaf, func(uint64) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("write cancellation error lost: %v", err)
	}
	if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed compose left output: %v", err)
	}
	if err := root.WriteFile(name, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	leaf.Source.Reader = leaf.Source.Reader.(cancelComposeReader).ReaderAt
	if _, err := composeVersion(t.Context(), root, name, layers, leaf, func(uint64) error { return nil }); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination not protected: %v", err)
	}
	if data, err := root.ReadFile(name); err != nil || string(data) != "keep" {
		t.Fatalf("existing destination was overwritten: %q, %v", data, err)
	}
}

func TestRepeatedCompositionRevertsToBaseAndKeepsChainTwoDeep(t *testing.T) {
	dir, layers, _, _ := versionChainFixture(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	layers = layers[:1]
	parent := baseName
	want := bytes.Repeat([]byte{'b'}, 6*mib)
	for generation, changes := range []map[uint64]byte{
		{0: 'A', 1: 'X'},
		{1: 'b', 2: 'B'},
		{0: 0, 2: 'b', 3: 'C'},
	} {
		const draft = "draft-11111111111111111111111111111111.vhdx"
		leaf := writeCompositionDraft(t, root, draft, parent, changes)
		next := fmt.Sprintf("version-%d.vhdx", 10+generation)
		info, err := composeVersion(t.Context(), root, next, layers, leaf, func(uint64) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		for index, value := range changes {
			copy(want[index*mib:], bytes.Repeat([]byte{value}, mib))
		}
		data, err := root.ReadFile(next)
		if err != nil {
			t.Fatal(err)
		}
		for index := range uint64(6) {
			state := le.Uint64(data[info.BATOffset+index*8:]) & 7
			wantState := uint64(vhdx.PayloadBlockFullyPresent)
			switch want[index*mib] {
			case 'b':
				wantState = vhdx.PayloadBlockNotPresent
			case 0:
				wantState = vhdx.PayloadBlockZero
			}
			if state != wantState {
				t.Fatalf("generation %d block %d: state %d, want %d", generation, index, state, wantState)
			}
		}
		source := versionSource{next, chainSource{bytes.NewReader(data), int64(len(data))}}
		_, composed, _, err := readVersionChain(t.Context(), layers[:1], nil, source)
		if err != nil {
			t.Fatalf("generation %d is not directly linked to V0: %v", generation, err)
		}
		got := make([]byte, len(want))
		if err := readAt(composed, got, 0); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("generation %d has incorrect effective sectors: %v", generation, err)
		}
		layers = append(layers[:1], source)
		parent = next
		if err := root.Remove(draft); err != nil {
			t.Fatal(err)
		}
	}
}

func writeCompositionDraft(t *testing.T, root *os.Root, name, parent string, changes map[uint64]byte) versionSource {
	t.Helper()
	info, err := vhdx.Inspect(filepath.Join(root.Name(), parent))
	if err != nil {
		t.Fatal(err)
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	indices := make([]uint64, 0, len(changes))
	for index := range changes {
		indices = append(indices, index)
	}
	slices.Sort(indices)
	opts := vhdx.CreateOptions{
		VirtualDiskSize: info.VirtualDiskSize, BlockSize: mib, VirtualDiskID: info.VirtualDiskID,
		LogicalSectorSize: info.LogicalSectorSize, PhysicalSectorSize: info.PhysicalSectorSize,
		Parent: &vhdx.ParentSpec{DataWriteGUID: info.DataWriteGUID, RelativePath: `.\` + parent},
	}
	err = vhdx.WriteDifferencing(t.Context(), file, opts, slices.Values(indices), func(index uint64, data []byte) (bool, error) {
		copy(data, bytes.Repeat([]byte{changes[index]}, len(data)))
		return true, nil
	})
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return versionSource{name, chainSource{bytes.NewReader(data), int64(len(data))}}
}

func TestComposeVersionTreatsSparseBaseHolesAsZero(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const size = 6 * mib
	baseFile, err := root.OpenFile(baseName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	err = vhdx.WriteDynamic(t.Context(), baseFile, vhdx.CreateOptions{VirtualDiskSize: size, BlockSize: mib}, slices.Values([]uint64{0, 1, 2}), func(_ uint64, data []byte) (bool, error) {
		copy(data, bytes.Repeat([]byte{'b'}, len(data)))
		return true, nil
	})
	if err := errors.Join(err, baseFile.Close()); err != nil {
		t.Fatal(err)
	}
	baseData, baseInfo := readVersionFixture(t, filepath.Join(dir, baseName))
	if !baseInfo.IsDynamicBase() {
		t.Fatalf("fixture base is not dynamic: %+v", baseInfo)
	}
	layers := []versionSource{{baseName, chainSource{bytes.NewReader(baseData), int64(len(baseData))}}}
	const draft = "draft-22222222222222222222222222222222.vhdx"
	leaf := writeCompositionDraft(t, root, draft, baseName, map[uint64]byte{0: 0, 1: 'b', 4: 0, 5: 'x'})
	const name = "version-1.vhdx"
	info, err := composeVersion(t.Context(), root, name, layers, leaf, func(uint64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	data, _ := readVersionFixture(t, filepath.Join(dir, name))
	for index, state := range []uint64{vhdx.PayloadBlockZero, vhdx.PayloadBlockNotPresent, vhdx.PayloadBlockNotPresent,
		vhdx.PayloadBlockNotPresent, vhdx.PayloadBlockNotPresent, vhdx.PayloadBlockFullyPresent} {
		if got := le.Uint64(data[info.BATOffset+uint64(index)*8:]) & 7; got != state {
			t.Fatalf("BAT[%d]=%d, want %d (zero writes over sparse base holes must not enter V1)", index, got, state)
		}
	}
	if info.FileSize != 5*mib {
		t.Fatalf("composed size %d, want exactly one payload block", info.FileSize)
	}
	_, composed, _, err := readVersionChain(t.Context(), layers, nil, versionSource{name, chainSource{bytes.NewReader(data), int64(len(data))}})
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, size)
	copy(want[mib:], bytes.Repeat([]byte{'b'}, 2*mib))
	copy(want[5*mib:], bytes.Repeat([]byte{'x'}, mib))
	got := make([]byte, size)
	if err := readAt(composed, got, 0); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("effective view differs from expected sparse-base composition: %v", err)
	}
}

func TestCompositionBitmapOnlySelectsAffectingSectors(t *testing.T) {
	bitmap := []byte{0x09, 0x80, 0x01}
	for _, test := range []struct {
		first, count uint64
		present      bool
	}{
		{0, 1, true}, {0, 0, false}, {1, 2, false}, {3, 1, true}, {4, 11, false},
		{8, 7, false}, {8, 8, true}, {16, 8, true}, {17, 7, false},
	} {
		if got := compositionBitmapPresent(bitmap, test.first, test.count); got != test.present {
			t.Fatalf("bitmap [%d,%d): %t, want %t", test.first, test.first+test.count, got, test.present)
		}
	}
}

func TestCompositionReadbackRejectsCorruptPayloadAndUnselectedOverride(t *testing.T) {
	dir, layers, leaf, _ := versionChainFixture(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "version-7.vhdx"
	info, err := composeVersion(t.Context(), root, name, layers, leaf, func(uint64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	base, effective, baseInfo, err := compositionChain(t.Context(), layers, leaf)
	if err != nil {
		t.Fatal(err)
	}
	block := uint64(info.BlockSize)
	candidates, err := compositionCandidates(t.Context(), base, effective, block)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, block)
	expected := sha256.New()
	for index := range candidates.each {
		if err := readAt(effective, buffer, index*block); err != nil {
			t.Fatal(err)
		}
		_, _ = expected.Write(buffer)
	}
	file, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	verify := func() error {
		_, err := verifyComposedVersion(t.Context(), file, base, baseInfo, candidates, block, expected.Sum(nil), uint64(info.FileSize))
		return err
	}
	if err := verify(); err != nil {
		t.Fatalf("original valid output: %v", err)
	}
	if _, err := file.WriteAt([]byte{'!'}, 4*mib); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err == nil {
		t.Fatal("readback accepted corrupted data")
	}
	if _, err := file.WriteAt([]byte{'1'}, 4*mib); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{vhdx.PayloadBlockZero}, int64(info.BATOffset)+5*8); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err == nil {
		t.Fatal("readback accepted an override outside candidates")
	}
}

type cancelComposeReader struct {
	io.ReaderAt
	cancel context.CancelFunc
}

func (reader cancelComposeReader) ReadAt(data []byte, offset int64) (int, error) {
	if offset >= 4*mib {
		reader.cancel()
	}
	return reader.ReaderAt.ReadAt(data, offset)
}

func TestCompositionStageCleansUpAfterDiskFull(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "version-7.vhdx"
	err = stageVersionComposition(t.Context(), root, name, func(file *os.File) error {
		if _, err := file.WriteString("incomplete"); err != nil {
			t.Fatal(err)
		}
		return syscall.ENOSPC
	})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("disk full error not preserved: %v", err)
	}
	if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial artifact still exists: %v", err)
	}
}

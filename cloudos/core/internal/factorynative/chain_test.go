package factorynative

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestFactoryChildEnvelopeFromRealVHDXWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blank.vhdx")
	registered := fixtureProfile(t)
	if err := vhdx.Create(path, vhdx.CreateOptions{VirtualDiskSize: 36 << 30, BlockSize: 2 << 20,
		Parent: &vhdx.ParentSpec{DataWriteGUID: registered.disk, RelativePath: `.\base.vhdx`, AbsoluteWin32Path: `W:\CloudOS\Boot\base.vhdx`}}); err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEnvelope(bytes.NewReader(data), info.FileSize); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDiskImage(bytes.NewReader(data), info, &diskImage{}, true); err != nil {
		t.Fatal(err)
	}
	for _, state := range []byte{vhdx.PayloadBlockUndefined, vhdx.PayloadBlockUnmapped} {
		data[info.BATOffset] = state
		if _, err := loadDiskImage(bytes.NewReader(data), info, &diskImage{}, true); err == nil {
			t.Fatalf("accepted blank with payload state %d", state)
		}
	}
	data[info.BATOffset] = 0
	data[256<<10] ^= 1
	if err := verifyEnvelope(bytes.NewReader(data), info.FileSize); err == nil {
		t.Fatal("accepted a corrupt redundant region table")
	}
}

func TestInnerNTFSIdentityRejectsDifferentOrMalformedBootSector(t *testing.T) {
	makeSector := func(serial uint64) []byte {
		data := make([]byte, 512)
		copy(data[3:], "NTFS    ")
		le.PutUint16(data[11:], 512)
		le.PutUint64(data[40:], 2047)
		le.PutUint64(data[72:], serial)
		le.PutUint16(data[510:], 0xaa55)
		return data
	}
	base := makeSector(0x1234567812345678)
	if err := sameInnerNTFS(base, bytes.Clone(base), 512, 2048); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{makeSector(2), base[:511], make([]byte, 512)} {
		if err := sameInnerNTFS(base, bad, 512, 2048); err == nil {
			t.Fatal("accepted a different or malformed inner volume")
		}
	}
}

func TestDifferencingReadsParentPartialFullAndZeroAcrossBoundaries(t *testing.T) {
	const block = 1 << 20
	parentData := bytes.Repeat([]byte{'p'}, 4*block)
	childData := bytes.Repeat([]byte{'c'}, 3*block)
	clear(childData[:block])
	childData[0] = 0x02
	parent := diskImage{reader: bytes.NewReader(parentData), size: 4 * block, block: block, sector: 512, ratio: 4096, bat: []uint64{6, block | 6, 2*block | 6, 3*block | 6}}
	childBAT := make([]uint64, 4097)
	childBAT[0], childBAT[1], childBAT[2], childBAT[3], childBAT[4096] = block|7, 2*block|6, 2, 0, 6
	child := diskImage{reader: bytes.NewReader(childData), size: 4 * block, block: block, sector: 512, ratio: 4096, bat: childBAT, parent: &parent}
	for _, fixture := range []struct {
		offset int64
		want   string
	}{
		{510, "ppcc"}, {1022, "ccpp"}, {block - 2, "ppcc"}, {2*block - 2, "cc\x00\x00"}, {3*block - 2, "\x00\x00pp"},
	} {
		got := make([]byte, len(fixture.want))
		if count, err := child.ReadAt(got, fixture.offset); err != nil || count != len(got) || string(got) != fixture.want {
			t.Fatalf("read %d: %q (%d, %v), want %q", fixture.offset, got, count, err, fixture.want)
		}
	}
	if count, err := child.ReadAt(make([]byte, 4), 4*block-2); count != 2 || !errors.Is(err, io.EOF) {
		t.Fatalf("end of disk yielded count=%d err=%v", count, err)
	}
}

func TestDifferencingRefusesReadsOfIndeterminateBlocks(t *testing.T) {
	const block = 1 << 20
	for _, test := range []struct {
		name  string
		entry uint64
	}{
		{"undefined without offset", vhdx.PayloadBlockUndefined},
		{"undefined with offset", 2*block | vhdx.PayloadBlockUndefined},
		{"unmapped without offset", vhdx.PayloadBlockUnmapped},
		{"unmapped with offset", 2*block | vhdx.PayloadBlockUnmapped},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := &diskImage{reader: bytes.NewReader(bytes.Repeat([]byte{'p'}, 3*block)),
				size: 2 * block, block: block, sector: 512, ratio: 4096, bat: []uint64{block | 6, 2*block | 6}}
			child := &diskImage{reader: bytes.NewReader(bytes.Repeat([]byte{'c'}, 3*block)),
				size: 2 * block, block: block, sector: 512, ratio: 4096, bat: []uint64{block | 6, test.entry}, parent: parent}
			for _, window := range []struct {
				offset int64
				count  int
				want   string
			}{{block + 16, 0, "????"}, {block - 2, 2, "cc??"}} {
				output := []byte("????")
				count, err := child.ReadAt(output, window.offset)
				if err == nil || !strings.Contains(err.Error(), "indeterminate VHDX payload") || count != window.count || string(output) != window.want {
					t.Fatalf("read at %#x: %q (%d, %v), want %q (%d, indeterminate payload)", window.offset, output, count, err, window.want, window.count)
				}
			}
		})
	}
}

func TestBATRejectsUnsafeExtentsAndReservedStates(t *testing.T) {
	const block = 1 << 20
	reserved := []extent{{0, block}, {block, 2 * block}}
	for _, fixture := range []struct {
		name    string
		entry   uint64
		bitmap  uint64
		wantErr bool
	}{
		{"parent fallback", 0, 0, false}, {"allocated", 2*block | 6, 0, false},
		{"overlap", block | 6, 0, true}, {"past end", 4*block | 6, 0, true},
		{"reserved bits", 2*block | 0x0e, 0, true}, {"offset on absent", 2 * block, 0, true}, {"offset on zero", 2*block | 2, 0, true},
		{"undefined", 1, 0, false}, {"unmapped", 3, 0, false},
		{"undefined with offset", 2*block | 1, 0, false}, {"unmapped with offset", 3*block | 3, 0, false},
		{"undefined overlaps metadata", block | 1, 0, true}, {"unmapped overlaps bitmap", 2*block | 3, 2*block | 6, true},
		{"undefined past end", 4*block | 1, 0, true}, {"unmapped past end", 4*block | 3, 0, true},
		{"reserved state 4", 4, 0, true}, {"reserved state 5", 5, 0, true}, {"no bitmap", 2*block | 7, 0, true},
		{"shared extent", 2*block | 7, 2*block | 6, true}, {"partial", 2*block | 7, 3*block | 6, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			bat := make([]uint64, 17)
			bat[0], bat[16] = fixture.entry, fixture.bitmap
			image := diskImage{size: block, block: block, sector: 512, ratio: 16, bat: bat, parent: &diskImage{}}
			if err := validateBAT(&image, 4*block, reserved); (err != nil) != fixture.wantErr {
				t.Fatalf("validateBAT: %v", err)
			}
		})
	}
	for _, state := range []uint64{vhdx.PayloadBlockUndefined, vhdx.PayloadBlockUnmapped} {
		image := diskImage{size: block, block: block, sector: 512, ratio: 16, bat: []uint64{2*block | state}}
		if err := validateBAT(&image, 4*block, reserved); err == nil {
			t.Fatalf("accepted state %d in fixed base", state)
		}
		image.bat = make([]uint64, 17)
		image.bat[1] = state
		image.parent = &diskImage{}
		if err := validateBAT(&image, 4*block, reserved); err == nil {
			t.Fatalf("accepted state %d beyond the virtual disk", state)
		}
	}
}

func TestLocatorBindsSameDirectoryAndExactParentGeneration(t *testing.T) {
	guid := fixtureProfile(t).disk
	parent := &vhdx.Info{VirtualDiskSize: 36 << 30, VirtualDiskID: guid, DataWriteGUID: guid, LogicalSectorSize: 512, PhysicalSectorSize: 4096}
	child := *parent
	child.HasParent = true
	child.Parent = &vhdx.ParentLocator{LocatorType: vhdx.ParentLocatorTypeVHDX, Entries: map[string]string{
		"relative_path": `.\base.vhdx`, "absolute_win32_path": `W:\CloudOS\Boot\base.vhdx`, "parent_linkage": guid.Braced(),
		"parent_linkage2": "{00000000-0000-0000-0000-000000000000}",
		"volume_path":     `\\?\Volume{2817075b-9813-4e35-b195-ff1dacfee662}\CloudOS\Boot\base.vhdx`,
	}}
	if err := checkLineage(parent, &child); err != nil {
		t.Fatal(err)
	}
	child.Parent.Entries["absolute_win32_path"] = `W:\CloudOS\Systems\Windows-factory\base.vhdx`
	child.Parent.Entries["volume_path"] = `\\?\Volume{2817075b-9813-4e35-b195-ff1dacfee662}\CloudOS\Systems\Windows-factory\base.vhdx`
	if err := checkLineage(parent, &child); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`..\base.vhdx`, `other\base.vhdx`, `base.vhdx:stream`, `D:\base.vhdx`} {
		child.Parent.Entries["relative_path"] = value
		if err := checkLineage(parent, &child); err == nil {
			t.Fatalf("accepted parent locator %q", value)
		}
	}
	child.Parent.Entries["relative_path"] = `base.vhdx`
	child.Parent.Entries["parent_linkage"] = fixtureProfile(t).esp.String()
	if err := checkLineage(parent, &child); err == nil {
		t.Fatal("accepted a different parent generation")
	}
}

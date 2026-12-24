package factorynative

import (
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func versionChainFixture(t *testing.T) (dir string, layers []versionSource, leaf versionSource, meters []*meteredReader) {
	t.Helper()
	dir = t.TempDir()
	names := []string{baseName, "version-1.vhdx", "version-3.vhdx", activeName}
	base := filepath.Join(dir, baseName)
	const size = 6 * mib
	if err := vhdx.Create(base, vhdx.CreateOptions{VirtualDiskSize: size, BlockSize: mib}); err != nil {
		t.Fatal(err)
	}
	data, info := readVersionFixture(t, base)
	data = append(data, bytes.Repeat([]byte{'b'}, size)...)
	for block := range size / mib {
		le.PutUint64(data[info.BATOffset+uint64(8*block):], uint64((4+block)*mib)|vhdx.PayloadBlockFullyPresent)
	}
	metadata := data[info.MetadataOffset:]
	for index := range le.Uint16(metadata[10:]) {
		entry := metadata[32+index*32:]
		if bytes.Equal(entry[:16], fileParamsID[:]) {
			le.PutUint32(metadata[le.Uint32(entry[16:])+4:], 1)
		}
	}
	if err := os.WriteFile(base, data, 0600); err != nil {
		t.Fatal(err)
	}
	for index, name := range names[1:] {
		path := filepath.Join(dir, name)
		_, err := vhdx.CreateDifferencing(filepath.Join(dir, names[index]), path, vhdx.DiffOptions{
			BlockSize: uint32(mib << (index % 2)), AbsoluteWin32Path: `W:\CloudOS\Systems\Windows-factory\` + names[index],
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sources := make([]versionSource, len(names))
	for index, name := range names {
		data, info := readVersionFixture(t, filepath.Join(dir, name))
		switch index {
		case 1:
			data = append(data, bytes.Repeat([]byte{'1'}, mib)...)
			le.PutUint64(data[info.BATOffset:], 4*mib|vhdx.PayloadBlockFullyPresent)
		case 2:
			data = append(data, bytes.Repeat([]byte{'2'}, 2*mib)...)
			data = append(data, make([]byte, mib)...)
			data[6*mib] = 2
			le.PutUint64(data[info.BATOffset:], 4*mib|vhdx.PayloadBlockPartiallyPresent)
			le.PutUint64(data[info.BATOffset+8:], vhdx.PayloadBlockZero)
			le.PutUint64(data[info.BATOffset+8*2048:], 6*mib|vhdx.SectorBitmapBlockPresent)
		case 3:
			data = append(data, bytes.Repeat([]byte{'a'}, mib)...)
			le.PutUint64(data[info.BATOffset+8:], 4*mib|vhdx.PayloadBlockFullyPresent)
		}
		meter := &meteredReader{ReaderAt: bytes.NewReader(data)}
		meters = append(meters, meter)
		sources[index] = versionSource{Name: name, Source: chainSource{Reader: meter, Size: int64(len(data))}}
	}
	return dir, sources[:3], sources[3], meters
}

func readVersionFixture(t *testing.T, path string) ([]byte, *vhdx.Info) {
	t.Helper()
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data, info
}

func TestVersionChainRealVHDXEnrollmentAndFastReads(t *testing.T) {
	_, layers, leaf, meters := versionChainFixture(t)
	ctx := context.Background()
	_, _, enrolled, err := readVersionChain(ctx, layers, nil, leaf)
	if err != nil || len(enrolled) != len(layers) {
		t.Fatalf("enroll returned %d fingerprints, %v", len(enrolled), err)
	}
	for _, meter := range meters {
		meter.bytes = 0
	}
	parent, active, fingerprints, err := readVersionChain(ctx, layers, enrolled, leaf)
	if err != nil || !slices.Equal(fingerprints, enrolled) {
		t.Fatalf("sealed chain: %v", err)
	}
	for index, meter := range meters {
		if meter.bytes <= 0 || meter.bytes > 3*mib || meter.bytes >= append(slices.Clone(layers), leaf)[index].Source.Size {
			t.Fatalf("file %d metadata reads: %d bytes", index, meter.bytes)
		}
	}
	for _, window := range []struct {
		image  *diskImage
		offset int64
		want   string
	}{
		{active, 510, "1122"}, {active, 1022, "2211"}, {active, mib - 2, "11aa"},
		{parent, mib - 2, "11bb"}, {active, 2*mib - 2, "aa\x00\x00"}, {active, 4*mib - 2, "\x00\x00bb"},
	} {
		output := make([]byte, len(window.want))
		if count, err := window.image.ReadAt(output, window.offset); err != nil || count != len(output) || string(output) != window.want {
			t.Fatalf("read at %d: %q (%d, %v), want %q", window.offset, output, count, err, window.want)
		}
	}
}

func TestAdoptedSealResolvesCatalogParents(t *testing.T) {
	dir, layers, active, _ := versionChainFixture(t)
	blank := filepath.Join(dir, blankName)
	if _, err := vhdx.CreateDifferencing(filepath.Join(dir, baseName), blank, vhdx.DiffOptions{AbsoluteWin32Path: `W:\CloudOS\Systems\Windows-factory\base.vhdx`}); err != nil {
		t.Fatal(err)
	}
	data, _ := readVersionFixture(t, blank)
	files := [3]chainSource{layers[0].Source, active.Source, {bytes.NewReader(data), int64(len(data))}}
	chain, err := readAdoptedSealChain(t.Context(), files, layers[1:])
	if err != nil {
		t.Fatal(err)
	}
	var got [4]byte
	if _, err := chain.disks[1].ReadAt(got[:], 510); err != nil || string(got[:]) != "1122" {
		t.Fatalf("wrong effective Windows layer: %q, %v", got, err)
	}
	if _, err := readAdoptedSealChain(t.Context(), files, nil); err == nil {
		t.Fatal("accepted active with its catalog parent missing")
	}
	files[1] = files[2]
	if _, err := readAdoptedSealChain(t.Context(), files, nil); err != nil {
		t.Fatal(err)
	}
}

func TestVersionLineageAllowsOnlySameParentLegacyFallbacks(t *testing.T) {
	const volume = `\\?\Volume{2817075b-9813-4e35-b195-ff1dacfee662}\CloudOS\Boot\`
	parent := &vhdx.Info{DataWriteGUID: fixtureProfile(t).disk}
	for _, name := range []string{baseName, "version-3.vhdx"} {
		for _, relative := range []string{name, `.\` + name} {
			entries := map[string]string{
				vhdx.ParentKeyLinkage:           parent.DataWriteGUID.Braced(),
				vhdx.ParentKeyRelativePath:      relative,
				vhdx.ParentKeyAbsoluteWin32Path: `W:\CloudOS\Boot\` + name,
				vhdx.ParentKeyVolumePath:        volume + name,
			}
			child := &vhdx.Info{HasParent: true, Parent: &vhdx.ParentLocator{LocatorType: vhdx.ParentLocatorTypeVHDX, Entries: entries}}
			if err := checkVersionLineage(name, parent, child); err != nil {
				t.Fatalf("rejected same-directory parent %q: %v", relative, err)
			}
			for _, bad := range []string{"", `..\` + name, `.\other.vhdx`, `W:\CloudOS\Boot\` + name} {
				entries[vhdx.ParentKeyRelativePath] = bad
				if err := checkVersionLineage(name, parent, child); err == nil {
					t.Fatalf("legacy fallback replaced relative parent %q", bad)
				}
			}
		}
	}
}

func TestVersionChainRejectsWrongLineage(t *testing.T) {
	dir, layers, leaf, _ := versionChainFixture(t)
	ctx := context.Background()
	_, _, fingerprints, err := readVersionChain(ctx, layers, nil, leaf)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		layers []versionSource
		seal   [][32]byte
		leaf   versionSource
	}{
		{"no base", layers[1:], nil, leaf},
		{"skip intermediate", []versionSource{layers[0], layers[2]}, nil, leaf},
		{"reorder", []versionSource{layers[0], layers[2], layers[1]}, nil, leaf},
		{"repeat name", append(slices.Clone(layers), layers[1]), nil, leaf},
		{"leaf aliases version", layers, nil, versionSource{Name: layers[2].Name, Source: leaf.Source}},
		{"leaf traversal", layers, nil, versionSource{Name: `..\active.vhdx`, Source: leaf.Source}},
		{"leaf uppercase", layers, nil, versionSource{Name: "ACTIVE.VHDX", Source: leaf.Source}},
		{"empty nonnil seal", layers, [][32]byte{}, leaf},
		{"missing layer seal", layers, fingerprints[:2], leaf},
		{"seal order", layers, [][32]byte{fingerprints[0], fingerprints[2], fingerprints[1]}, leaf},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent, active, got, err := readVersionChain(ctx, test.layers, test.seal, test.leaf)
			if err == nil || parent != nil || active != nil || got != nil {
				t.Fatalf("wrong chain returned usable results: %v", err)
			}
		})
	}

	_, top := readVersionFixture(t, filepath.Join(dir, layers[2].Name))
	_, base := readVersionFixture(t, filepath.Join(dir, baseName))
	for _, test := range []struct {
		name    string
		linkage vhdx.GUID
		rel     string
		abs     string
		volume  string
		diskID  vhdx.GUID
		sector  uint32
	}{
		{name: "correct name wrong linkage", linkage: base.DataWriteGUID, rel: layers[2].Name},
		{name: "correct linkage wrong name", rel: layers[1].Name},
		{name: "traversal", rel: `..\` + layers[2].Name},
		{name: "case alias", rel: strings.ToUpper(layers[2].Name)},
		{name: "stream", rel: layers[2].Name + ":data"},
		{name: "wrong absolute fallback", abs: `W:\CloudOS\Systems\Windows-factory\base.vhdx`},
		{name: "absolute escape", abs: `W:\CloudOS\Systems\Windows-factory\..\Windows-factory\` + layers[2].Name},
		{name: "wrong legacy absolute parent", abs: `W:\CloudOS\Boot\base.vhdx`},
		{name: "legacy absolute escape", abs: `W:\CloudOS\Boot\..\Boot\` + layers[2].Name},
		{name: "legacy absolute subdirectory", abs: `W:\CloudOS\Boot\other\` + layers[2].Name},
		{name: "legacy absolute stream", abs: `W:\CloudOS\Boot\` + layers[2].Name + `:stream`},
		{name: "foreign directory", abs: `W:\CloudOS\Systems\Windows-123\` + layers[2].Name},
		{name: "volume fallback", volume: `\\?\Volume{some-id}\CloudOS\Systems\Windows-factory\` + layers[2].Name},
		{name: "wrong legacy volume parent", volume: `\\?\Volume{2817075b-9813-4e35-b195-ff1dacfee662}\CloudOS\Boot\base.vhdx`},
		{name: "legacy volume escape", volume: `\\?\Volume{2817075b-9813-4e35-b195-ff1dacfee662}\CloudOS\Boot\..\Boot\` + layers[2].Name},
		{name: "foreign virtual disk", diskID: base.FileWriteGUID},
		{name: "mismatched sectors", sector: 4096},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.linkage.IsZero() {
				test.linkage = top.DataWriteGUID
			}
			if test.rel == "" {
				test.rel = layers[2].Name
			}
			if test.diskID.IsZero() {
				test.diskID = top.VirtualDiskID
			}
			if test.sector == 0 {
				test.sector = top.LogicalSectorSize
			}
			path := filepath.Join(t.TempDir(), activeName)
			if err := vhdx.Create(path, vhdx.CreateOptions{VirtualDiskSize: top.VirtualDiskSize, VirtualDiskID: test.diskID,
				LogicalSectorSize: test.sector, PhysicalSectorSize: top.PhysicalSectorSize, Parent: &vhdx.ParentSpec{
					DataWriteGUID: test.linkage, RelativePath: test.rel, AbsoluteWin32Path: test.abs, VolumePath: test.volume,
				}}); err != nil {
				t.Fatal(err)
			}
			data, _ := readVersionFixture(t, path)
			if _, _, _, err := readVersionChain(ctx, layers, fingerprints, versionSource{activeName, chainSource{bytes.NewReader(data), int64(len(data))}}); err == nil {
				t.Fatal("accepted invalid leaf")
			}
		})
	}
}

func TestVersionChainRejectsChangedImmutableMetadata(t *testing.T) {
	_, layers, leaf, meters := versionChainFixture(t)
	ctx := context.Background()
	_, _, expected, err := readVersionChain(ctx, layers, nil, leaf)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func([]byte)
	}{
		{"header", func(data []byte) {
			for _, offset := range []int{64 << 10, 128 << 10} {
				header := data[offset : offset+4096]
				header[16] ^= 1
				clear(header[4:8])
				le.PutUint32(header[4:], crc32.Checksum(header, crc32c))
			}
		}},
		{"BAT", func(data []byte) { data[3*mib+8] = vhdx.PayloadBlockNotPresent }},
		{"sector bitmap", func(data []byte) { data[6*mib] ^= 4 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := make([]byte, layers[2].Source.Size)
			if _, err := meters[2].ReaderAt.ReadAt(data, 0); err != nil {
				t.Fatal(err)
			}
			test.change(data)
			changed := slices.Clone(layers)
			changed[2].Source.Reader = bytes.NewReader(data)
			if _, _, _, err := readVersionChain(ctx, changed, expected, leaf); err == nil || !strings.Contains(err.Error(), "metadata") {
				t.Fatalf("changed immutable %s: %v", test.name, err)
			}
		})
	}
}

func TestVersionChainBoundsAndCancellation(t *testing.T) {
	_, layers, leaf, meters := versionChainFixture(t)
	ctx := context.Background()
	_, _, expected, err := readVersionChain(ctx, layers, nil, leaf)
	if err != nil {
		t.Fatal(err)
	}
	before := meters[0].bytes
	if _, _, _, err := readVersionChain(ctx, make([]versionSource, 64), nil, leaf); err == nil || !strings.Contains(err.Error(), "depth") || meters[0].bytes != before {
		t.Fatalf("excessive depth: %v", err)
	}
	for _, name := range []string{"version-0.vhdx", "version-01.vhdx", "version-+1.vhdx", "version-18446744073709551616.vhdx", "version-1.VHDX", `sub\version-1.vhdx`} {
		changed := slices.Clone(layers)
		changed[1].Name = name
		if _, _, _, err := readVersionChain(ctx, changed, nil, leaf); err == nil || !strings.Contains(err.Error(), "name") || meters[0].bytes != before {
			t.Fatalf("invalid enrolled name %q: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	parent, active, _, err := readVersionChain(ctx, layers, expected, leaf)
	if err != nil {
		t.Fatal(err)
	}
	output := make([]byte, mib)
	for index := 0; index < quickActiveBytes/mib; index++ {
		if _, err := parent.ReadAt(output, 4*mib); err != nil {
			t.Fatalf("read within the shared budget: %v", err)
		}
	}
	if _, err := active.ReadAt(output, mib); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("parent and active did not share a bound: %v", err)
	}
	if err := active.versionReadBudgetError(); err == nil {
		t.Fatal("a consumer could ignore the exhausted read budget")
	}
	cancel()
	if _, err := active.ReadAt(output[:1], 2*mib); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled zero-block read: %v", err)
	}
	if _, _, _, err := readVersionChain(ctx, layers, expected, leaf); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled chain read: %v", err)
	}
}

func TestVersionChainCertifiesEffectiveWindowsVolume(t *testing.T) {
	_, layers, leaf, meters := versionChainFixture(t)
	base := make([]byte, layers[0].Source.Size)
	if _, err := meters[0].ReaderAt.ReadAt(base, 0); err != nil {
		t.Fatal(err)
	}
	const sector = 512
	virtual := base[4*mib:]
	clear(virtual)
	table := make([]byte, 128*128)
	for index, kind := range []string{msrType, basicType} {
		entry := table[index*128:]
		partType, partID := mustDiskGUID(kind), mustDiskGUID(kind)
		copy(entry[:16], partType[:])
		copy(entry[16:32], partID[:])
		le.PutUint64(entry[32:], uint64(4096+index*128))
		le.PutUint64(entry[40:], uint64(4096+(index+1)*128-1))
	}
	last := uint64(len(virtual)/sector - 1)
	virtual[446+4] = 0xee
	le.PutUint32(virtual[446+8:], 1)
	le.PutUint32(virtual[446+12:], uint32(last))
	clear(virtual[462:510])
	le.PutUint16(virtual[510:], 0xaa55)
	for _, location := range []struct{ current, other, entries uint64 }{{1, last, 2}, {last, 1, last - 32}} {
		header := virtual[location.current*sector:][:sector]
		clear(header)
		copy(header, "EFI PART")
		le.PutUint32(header[8:], 0x10000)
		le.PutUint32(header[12:], 92)
		le.PutUint64(header[24:], location.current)
		le.PutUint64(header[32:], location.other)
		le.PutUint64(header[40:], 34)
		le.PutUint64(header[48:], last-33)
		diskID := fixtureProfile(t).disk
		copy(header[56:], diskID[:])
		le.PutUint64(header[72:], location.entries)
		le.PutUint32(header[80:], 128)
		le.PutUint32(header[84:], 128)
		le.PutUint32(header[88:], crc32.ChecksumIEEE(table))
		le.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		copy(virtual[location.entries*sector:], table)
	}
	boot := virtual[4224*sector:][:sector]
	copy(boot[3:], "NTFS    ")
	le.PutUint16(boot[11:], sector)
	le.PutUint64(boot[40:], 127)
	le.PutUint64(boot[72:], 12345)
	le.PutUint16(boot[510:], 0xaa55)
	layers[0].Source.Reader = bytes.NewReader(base)
	for index := 1; index < len(layers); index++ {
		data := make([]byte, layers[index].Source.Size)
		if _, err := meters[index].ReaderAt.ReadAt(data, 0); err != nil {
			t.Fatal(err)
		}
		clear(data[3*mib : 4*mib])
		layers[index].Source.Reader = bytes.NewReader(data)
	}
	parent, active, _, err := readVersionChain(context.Background(), layers, nil, leaf)
	if err != nil {
		t.Fatal(err)
	}
	part, expected, err := windowsVolume(parent)
	if err != nil {
		t.Fatal(err)
	}
	got, err := certifyVersionVolume(active, expected)
	if err != nil || got != part {
		t.Fatalf("certify inherited Windows identity: %+v, %v", got, err)
	}
	expected[0] ^= 1
	if _, err := certifyVersionVolume(active, expected); err == nil {
		t.Fatal("accepted Windows volume with a different enrolled identity")
	}
}

func TestVersionChainRequiresEmptyTemplate(t *testing.T) {
	dir, layers, leaf, _ := versionChainFixture(t)
	leaf.Name = "blank-3.vhdx"
	if _, _, _, err := readVersionChain(context.Background(), layers, nil, leaf); err == nil || !strings.Contains(err.Error(), "unallocated") {
		t.Fatalf("nonempty template: %v", err)
	}
	path := filepath.Join(dir, leaf.Name)
	if _, err := vhdx.CreateDifferencing(filepath.Join(dir, layers[2].Name), path, vhdx.DiffOptions{
		AbsoluteWin32Path: `W:\CloudOS\Systems\Windows-factory\` + layers[2].Name,
	}); err != nil {
		t.Fatal(err)
	}
	data, _ := readVersionFixture(t, path)
	leaf.Source = chainSource{bytes.NewReader(data), int64(len(data))}
	if _, _, _, err := readVersionChain(context.Background(), layers, nil, leaf); err != nil {
		t.Fatal(err)
	}
}

func TestVersionChainAllowsOnlyExactGeneratedLeafNames(t *testing.T) {
	_, layers, leaf, _ := versionChainFixture(t)
	ctx := context.Background()
	const identifier = "00112233445566778899aabbccddeeff"
	for _, prefix := range []string{"stage-", "draft-"} {
		leaf.Name = prefix + identifier + ".vhdx"
		if _, _, _, err := readVersionChain(ctx, layers, nil, leaf); err != nil {
			t.Fatalf("generated leaf %s: %v", leaf.Name, err)
		}
		changed := slices.Clone(layers)
		changed[2].Name = leaf.Name
		if _, _, _, err := readVersionChain(ctx, changed, nil, leaf); err == nil || !strings.Contains(err.Error(), "enrolled VHDX name") {
			t.Fatalf("generated name accepted as ancestor: %v", err)
		}
		for _, invalid := range []string{prefix + identifier[1:] + ".vhdx", prefix + identifier + "0.vhdx",
			prefix + strings.ToUpper(identifier) + ".vhdx", prefix + "g" + identifier[1:] + ".vhdx",
			`..\` + leaf.Name, leaf.Name + ":stream", prefix + identifier + ".VHDX"} {
			if _, _, _, err := readVersionChain(ctx, layers, nil, versionSource{invalid, leaf.Source}); err == nil || !strings.Contains(err.Error(), "leaf VHDX name") {
				t.Fatalf("malformed leaf %q: %v", invalid, err)
			}
		}
	}
}

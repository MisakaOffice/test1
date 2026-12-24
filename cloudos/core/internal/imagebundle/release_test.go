package imagebundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestDescribeSealedUsesVerifiedVHDXMetadata(t *testing.T) {
	dir := t.TempDir()
	base := fixtureBase(t, dir)
	child := filepath.Join(dir, "published.vhdx")
	if _, err := vhdx.CreateDifferencing(base, child, vhdx.DiffOptions{AbsoluteWin32Path: `W:\CloudOS\Boot\base.vhdx`}); err != nil {
		t.Fatal(err)
	}
	fileSource := func(path string) Source {
		data := mustRead(t, path)
		return Source{Reader: bytes.NewReader(data), Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	}
	baseSource, childSource := fileSource(base), fileSource(child)
	history, err := imagerelease.New("win10-ltsc", baseSource.SHA256, strings.Repeat("1", 32), childSource.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	request := ExportRequest{SystemID: "win10-ltsc", DefaultSlot: SlotV1, V0: baseSource, V1: &childSource, Release: &history}
	manifest, err := DescribeSealed(context.Background(), request)
	if err != nil || manifest.Version != Version || manifest.V1 == nil || manifest.V1.ParentDataGUID != manifest.V0.DataWriteGUID {
		t.Fatalf("manifest = %+v, error = %v", manifest, err)
	}
	request.V1.SHA256 = strings.Repeat("9", 64)
	if _, err := DescribeSealed(context.Background(), request); !errors.Is(err, ErrFormat) {
		t.Fatalf("unbound history: %v", err)
	}
}

func TestVersionedRawManifestRetainsHistory(t *testing.T) {
	manifest := testReleaseManifest(t)
	header, size, err := rawHeader(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(header[8:]); got != 2 {
		t.Fatalf("header format = %d", got)
	}
	read, err := readManifest(bytes.NewReader(header), size)
	if err != nil || !sameManifest(manifest, read) || !read.Release.Equal(*manifest.Release) {
		t.Fatalf("release manifest failed round-trip: %+v, %v", read, err)
	}
	manifest.Version, manifest.Release = 1, nil
	manifest.V0.Offset, manifest.V1.Offset = Alignment, Alignment+manifest.V0.Size
	header, size, err = rawHeader(manifest)
	if err != nil {
		t.Fatal(err)
	}
	read, err = readManifest(bytes.NewReader(header), size)
	if err != nil || !sameManifest(manifest, read) || read.Release != nil {
		t.Fatalf("legacy manifest failed round-trip: %+v, %v", read, err)
	}
}

func TestRawManifestRejectsUnboundRelease(t *testing.T) {
	for name, change := range map[string]func(*Manifest){
		"legacy format": func(manifest *Manifest) { manifest.Version = 1 },
		"system":        func(manifest *Manifest) { manifest.SystemID = "other" },
		"image":         func(manifest *Manifest) { manifest.V1.SHA256 = strings.Repeat("d", 64) },
		"missing V1":    func(manifest *Manifest) { manifest.V1 = nil },
		"corrupt chain": func(manifest *Manifest) { manifest.Release.Records[0].Revision++ },
	} {
		t.Run(name, func(t *testing.T) {
			manifest := testReleaseManifest(t)
			change(&manifest)
			if _, _, err := rawHeader(manifest); !errors.Is(err, ErrFormat) {
				t.Fatalf("accepted unbound release: %v", err)
			}
		})
	}
	manifest := testReleaseManifest(t)
	compacted := manifest
	compacted.V0.SHA256 = strings.Repeat("d", 64)
	if _, _, err := rawHeader(compacted); err != nil {
		t.Fatalf("a compacted V0 (file digest differs from the release lineage) must stay valid: %v", err)
	}
	if compacted.BaseIdentity() != manifest.Release.Records[0].V0Digest || compacted.BaseIdentity() == compacted.V0.SHA256 {
		t.Fatalf("BaseIdentity must follow the release lineage, got %s", compacted.BaseIdentity())
	}
	header, size, err := rawHeader(manifest)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(header[8:], 1)
	if _, err := readManifest(bytes.NewReader(header), size); !errors.Is(err, ErrFormat) {
		t.Fatalf("accepted differing RAW and manifest versions: %v", err)
	}
}

func TestReleaseManifestRejectsDuplicateAndUnknownFields(t *testing.T) {
	manifest := testReleaseManifest(t)
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{`"revision":1,`, `"extra":0,`, `"parentID":null,`} {
		changed := bytes.Replace(data, []byte(`"records":[{`), []byte(`"records":[{`+extra), 1)
		if err := decodeManifest(changed, Version, &Manifest{}); err == nil {
			t.Fatalf("accepted noncanonical release field %s", extra)
		}
	}
	if err := decodeManifest(data, legacyVersion, &Manifest{}); err == nil {
		t.Fatal("legacy decoder accepted the release field")
	}
}

func TestReleaseManifestComparisonBindsAncestry(t *testing.T) {
	manifest := testReleaseManifest(t)
	changed := manifest
	other, err := imagerelease.New(manifest.SystemID, manifest.V0.SHA256, strings.Repeat("2", 32), manifest.V1.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	changed.Release = &other
	if sameManifest(manifest, changed) {
		t.Fatal("accepted a different release for identical VHDX members")
	}
}

func testReleaseManifest(t *testing.T) Manifest {
	t.Helper()
	base := Member{Slot: SlotV0, Offset: releaseAlignment, Size: 4 << 20, SHA256: strings.Repeat("a", 64), VirtualSize: 4 << 20,
		VirtualDiskID: "E3C9E316-0B5C-4DB8-817D-F92DF00215AE", FileWriteGUID: "E3C9E316-0B5C-4DB8-817D-F92DF00215AA", DataWriteGUID: "E3C9E316-0B5C-4DB8-817D-F92DF00215AB"}
	image := base
	image.Slot, image.Offset, image.SHA256 = SlotV1, base.Offset+base.Size, strings.Repeat("b", 64)
	image.FileWriteGUID, image.DataWriteGUID = "E3C9E316-0B5C-4DB8-817D-F92DF00215AC", "E3C9E316-0B5C-4DB8-817D-F92DF00215AD"
	image.ParentDataGUID = base.DataWriteGUID
	history, err := imagerelease.New("win10-ltsc", base.SHA256, strings.Repeat("1", 32), strings.Repeat("c", 64))
	if err == nil {
		history, err = history.Append(image.SHA256)
	}
	if err != nil {
		t.Fatal(err)
	}
	return Manifest{Version: 2, SystemID: "win10-ltsc", DefaultSlot: SlotV0, V0: base, V1: &image, Release: &history}
}

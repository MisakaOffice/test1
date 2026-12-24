package imagebundle

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestOpenVHDAcceptsSparseDynamicBaseButNotFixedHoles(t *testing.T) {
	path := fixtureBase(t, t.TempDir())
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	data := mustRead(t, path)
	le := binary.LittleEndian
	// Blocks 2 and 3 hold no GPT or NTFS metadata in the fixture; mark one
	// NotPresent and one Zero as a compacted base would.
	le.PutUint64(data[info.BATOffset+2*8:], 0)
	le.PutUint64(data[info.BATOffset+3*8:], 2)
	disk, err := openVHD(bytes.NewReader(data), uint64(len(data)), nil)
	if err != nil {
		t.Fatalf("sparse dynamic base rejected: %v", err)
	}
	hole := make([]byte, 4096)
	if err := readAt(disk, hole, 2<<20); err != nil || !bytes.Equal(hole, make([]byte, len(hole))) {
		t.Fatalf("NotPresent base block did not read as zero: %v", err)
	}
	if _, err := windowsLayout(disk); err != nil {
		t.Fatalf("Windows layout of sparse base: %v", err)
	}
	for _, state := range []uint64{1, 3, 7} {
		variant := bytes.Clone(data)
		le.PutUint64(variant[info.BATOffset+2*8:], state)
		if _, err := openVHD(bytes.NewReader(variant), uint64(len(variant)), nil); !errors.Is(err, ErrFormat) {
			t.Fatalf("dynamic base accepted state %d: %v", state, err)
		}
	}
	fixed := bytes.Clone(data)
	meta := fixed[info.MetadataOffset:]
	for index := range le.Uint16(meta[10:]) {
		entry := meta[32+index*32:]
		if vhdx.GUID(entry[:16]) == paramsID {
			le.PutUint32(meta[le.Uint32(entry[16:])+4:], 1)
		}
	}
	if _, err := openVHD(bytes.NewReader(fixed), uint64(len(fixed)), nil); !errors.Is(err, ErrFormat) {
		t.Fatalf("fixed base accepted NotPresent blocks: %v", err)
	}
}

func TestManifestBaseIdentityPrefersReleaseLineage(t *testing.T) {
	manifest := testReleaseManifest(t)
	if got := manifest.BaseIdentity(); got != manifest.Release.Records[0].V0Digest || got != manifest.V0.SHA256 {
		t.Fatalf("release-bound identity %q", got)
	}
	manifest.V0.SHA256 = strings.Repeat("f", 64)
	if got := manifest.BaseIdentity(); got != strings.Repeat("a", 64) {
		t.Fatalf("compacted base must keep its lineage identity, got %q", got)
	}
	manifest.Release = nil
	if got := manifest.BaseIdentity(); got != strings.Repeat("f", 64) {
		t.Fatalf("release-less identity must be the V0 file hash, got %q", got)
	}
}

package factorynative

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestSparseBaseLoadsAndReadsHolesAsZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), baseName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	err = vhdx.WriteDynamic(t.Context(), file, vhdx.CreateOptions{VirtualDiskSize: 3 * mib, BlockSize: mib}, slices.Values([]uint64{1}), func(_ uint64, data []byte) (bool, error) {
		copy(data, bytes.Repeat([]byte{'b'}, len(data)))
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := readEnvelope(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDynamicBase() {
		t.Fatalf("expected a dynamic base: %+v", info)
	}
	image, err := loadDiskImage(bytes.NewReader(data), info, nil, false)
	if err != nil {
		t.Fatalf("sparse base rejected: %v", err)
	}
	got := make([]byte, 3*mib)
	if err := readAt(image, got, 0); err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 3*mib)
	copy(want[mib:], bytes.Repeat([]byte{'b'}, mib))
	if !bytes.Equal(got, want) {
		t.Fatal("sparse base holes did not read as zero")
	}
	window := make([]byte, 4)
	if count, err := image.ReadAt(window, mib-2); err != nil || count != 4 || string(window) != "\x00\x00bb" {
		t.Fatalf("straddling read: %q (%d, %v)", window, count, err)
	}
	for _, state := range []uint64{vhdx.PayloadBlockPartiallyPresent, vhdx.PayloadBlockUndefined, vhdx.PayloadBlockUnmapped} {
		variant := *image
		variant.bat = slices.Clone(image.bat)
		variant.bat[0] = state
		if err := validateBAT(&variant, uint64(len(data)), []extent{{0, mib}}); err == nil {
			t.Fatalf("dynamic base accepted BAT state %d", state)
		}
	}
	fixed := *image
	fixed.fixed = true
	if err := validateBAT(&fixed, uint64(len(data)), []extent{{0, mib}}); err == nil {
		t.Fatal("fixed base accepted NotPresent blocks")
	}
}

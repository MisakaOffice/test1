package oscapture

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestNormalizedImageCopiesOnlySelectedNTFS(t *testing.T) {
	volume := testVolume(8192)
	copy(volume[16384:], "selected Windows volume, including filesystem metadata")
	path := filepath.Join(t.TempDir(), "normalized.raw")
	if err := stageRaw(context.Background(), path, bytes.NewReader(volume), int64(len(volume)), nil); err != nil {
		t.Fatal(err)
	}
	disk, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	info, _ := disk.Stat()
	table, err := readGPT(disk, info.Size(), 512)
	if err != nil {
		t.Fatal(err)
	}
	if len(table.parts) != 2 || !strings.EqualFold(table.parts[0].kind.String(), msrType) || !strings.EqualFold(table.parts[1].kind.String(), basicType) {
		t.Fatalf("want MSR and one basic data partition, got %+v", table.parts)
	}
	part := table.parts[1]
	got := make([]byte, len(volume))
	if _, err := disk.ReadAt(got, int64(part.first)*512); err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(volume)
	for _, boot := range [][]byte{want[:512], want[len(want)-512:]} {
		binary.LittleEndian.PutUint32(boot[28:], uint32(part.first))
	}
	if !bytes.Equal(got, want) || part.count != uint64(len(volume)/512) || table.parts[0].count != 16*2048 {
		t.Fatal("capture changed the selected volume outside the hidden-sector field or changed its extent")
	}
	if err := requireMatchingPartition(table, 2, part.id.String(), int64(part.first)*512, int64(part.count)*512); err != nil {
		t.Fatal(err)
	}
	if err := requireMatchingPartition(table, 2, part.id.String(), int64(part.first)*512+512, int64(part.count)*512); err == nil {
		t.Fatal("accepted a shifted kernel partition")
	}
}

func TestStageRawRefusesUnverifiedVolumeBeforeCreatingFile(t *testing.T) {
	for _, mutate := range []func([]byte){
		func(data []byte) { copy(data[3:], "-FVE-FS-") },
		func(data []byte) { data[len(data)-512+72] ^= 1 },
		func(data []byte) { binary.LittleEndian.PutUint64(data[40:], 1<<55) },
	} {
		volume := testVolume(8192)
		mutate(volume)
		path := filepath.Join(t.TempDir(), "must-not-exist.raw")
		if err := stageRaw(context.Background(), path, bytes.NewReader(volume), int64(len(volume)), nil); err == nil {
			t.Fatal("unsafe volume accepted")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("staging path touched: %v", err)
		}
	}
}

func TestCancellationRemovesUnpublishedWorkspace(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	volume := testVolume(16384)
	_, err := buildBundle(ctx, filepath.Join(root, "canceled.cloudos.qcow2"), bytes.NewReader(volume), int64(len(volume)), "must-not-run", func(progress Progress) {
		if progress.Phase == "capture" && progress.Done > 0 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("capture did not stop: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("interrupted capture left output: %v %v", entries, err)
	}
}

func TestCaptureEligibilityRejectsUnsafeMedia(t *testing.T) {
	base := System{Kind: "windows", CanExport: true, SizeBytes: 8 << 30, diskNumber: "8:0"}
	target := Target{CanExport: true, Filesystem: "exfat", SizeBytes: 100 << 30, diskNumber: "8:16"}
	tests := map[string]struct {
		modify func(*System, *Target)
		want   string
	}{
		"linux":                 {func(source *System, _ *Target) { source.Kind = "linux" }, "Windows"},
		"same physical disk":    {func(source *System, dest *Target) { dest.diskNumber = source.diskNumber }, "same physical disk"},
		"unknown parent":        {func(_ *System, dest *Target) { dest.diskNumber = "" }, "physical"},
		"FAT32 without staging": {func(_ *System, dest *Target) { dest.Filesystem = "vfat" }, "FAT32"},
		"blocked target":        {func(_ *System, dest *Target) { dest.CanExport = false; dest.Reason = "in use" }, "in use"},
		"undersized":            {func(_ *System, dest *Target) { dest.SizeBytes = 9 << 30 }, "space"},
	}
	if _, err := checkSelection(base, target); err != nil {
		t.Fatal(err)
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			source, dest := base, target
			test.modify(&source, &dest)
			if _, err := checkSelection(source, dest); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("wanted %q refusal, got %v", test.want, err)
			}
		})
	}
}

func TestBundleRoundTripPreservesSelectedVolume(t *testing.T) {
	tool := os.Getenv("OSCAPTURE_QEMU_IMG")
	if tool == "" {
		var err error
		tool, err = exec.LookPath("qemu-img")
		if err != nil {
			t.Skip("qemu-img unavailable; set OSCAPTURE_QEMU_IMG")
		}
	}
	volume := testVolume(8192)
	copy(volume[24576:], "capture fixture marker")
	before := bytes.Clone(volume)
	root := t.TempDir()
	destination := filepath.Join(root, "selected.cloudos.qcow2")
	manifest, err := buildBundle(t.Context(), destination, bytes.NewReader(volume), int64(len(volume)), tool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.DefaultSlot != imagebundle.SlotV0 || manifest.V1 != nil || !strings.HasPrefix(manifest.SystemID, "win-") || !bytes.Equal(volume, before) {
		t.Fatalf("unexpected manifest or modified source: %+v", manifest)
	}
	if _, err := buildBundle(t.Context(), destination, bytes.NewReader(volume), int64(len(volume)), tool, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing bundle was not refused: %v", err)
	}
	mediaFile, err := os.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer mediaFile.Close()
	mediaInfo, err := mediaFile.Stat()
	if err != nil {
		t.Fatal(err)
	}
	input := imagebundle.Source{Reader: mediaFile, Size: mediaInfo.Size()}
	backingParent := root
	if volume := os.Getenv("OSCAPTURE_TEST_BACKING_DIR"); volume != "" {
		var err error
		backingParent, err = os.MkdirTemp(volume, "cloudos-roundtrip-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(backingParent); err != nil {
				t.Error(err)
			}
		})
	}
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(backingParent, "cache")}
	var ids []string
	for _, name := range []string{"教学", "考试"} {
		added, err := catalog.ImportWindowsBundle(t.Context(), input, manifest, name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, added.InstanceID)
	}
	if ids[0] == ids[1] {
		t.Fatal("import reused instance ID")
	}
	if err := catalog.Delete(ids[0]); err != nil {
		t.Fatal(err)
	}
	view, err := catalog.List()
	if err != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != ids[1] || view.Systems[0].V0SHA256 != manifest.V0.SHA256 {
		t.Fatal("sibling lost", view, err)
	}
	preview, err := imagebundle.Preview(t.Context(), input, imagebundle.Options{})
	if err != nil || preview != manifest || preview.Version != 1 || preview.V1 != nil || preview.Release != nil {
		t.Fatalf("portable reader did not preview the captured manifest as V0-only RAW v1: %+v, %v", preview, err)
	}
	var unexpectedOutput bytes.Buffer
	if err := imagebundle.ExtractTo(t.Context(), input, preview, &unexpectedOutput, io.Discard, imagebundle.Options{}); !errors.Is(err, imagebundle.ErrFormat) || unexpectedOutput.Len() != 0 {
		t.Fatalf("two-slot extraction did not fail before writing for a V0-only package: %v", err)
	}
	stale := preview
	stale.SystemID += "-stale"
	if err := imagebundle.ExtractTo(t.Context(), input, stale, &unexpectedOutput, nil, imagebundle.Options{}); !errors.Is(err, imagebundle.ErrIntegrity) || unexpectedOutput.Len() != 0 {
		t.Fatalf("stale preview did not fail before writing: %v", err)
	}
	fixed := filepath.Join(root, imagebundle.V0Filename)
	v0, err := os.OpenFile(fixed, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(imagebundle.ExtractTo(t.Context(), input, preview, v0, nil, imagebundle.Options{}), v0.Close()); err != nil {
		t.Fatalf("portable reader could not extract V0: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, imagebundle.V1Filename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("V0-only extraction unexpectedly created V1: %v", err)
	}
	info, err := vhdx.Inspect(fixed)
	if err != nil || !info.IsDynamicBase() || info.BlockSize != 2<<20 {
		t.Fatalf("not a dynamic standalone 2 MiB-block VHDX: %+v %v", info, err)
	}
	raw := filepath.Join(root, "readback.raw")
	if err := runTool(t.Context(), tool, "convert", "-f", "vhdx", "-O", "raw", fixed, raw); err != nil {
		t.Fatal(err)
	}
	disk, err := os.Open(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	got := make([]byte, len(volume))
	if err := readExact(disk, got, dataStart*sector512); err != nil {
		t.Fatal(err)
	}
	le.PutUint32(before[28:], dataStart)
	le.PutUint32(before[len(before)-sector512+28:], dataStart)
	if !bytes.Equal(got, before) {
		t.Fatal("bundle round trip changed NTFS payload")
	}
}

func TestImportVersionedQCOWWithDefaultV0(t *testing.T) {
	tool := os.Getenv("OSCAPTURE_QEMU_IMG")
	if tool == "" {
		var err error
		tool, err = exec.LookPath("qemu-img")
		if err != nil {
			t.Skip("qemu-img unavailable")
		}
	}
	root := t.TempDir()
	raw, base, child := filepath.Join(root, "disk.raw"), filepath.Join(root, imagebundle.V0Filename), filepath.Join(root, imagebundle.V1Filename)
	volume := testVolume(8192)
	if err := stageRaw(t.Context(), raw, bytes.NewReader(volume), int64(len(volume)), nil); err != nil {
		t.Fatal(err)
	}
	if err := convertFixed(t.Context(), tool, raw, base); err != nil {
		t.Fatal(err)
	}
	if _, err := vhdx.CreateDifferencing(base, child, vhdx.DiffOptions{AbsoluteWin32Path: `W:\CloudOS\Boot\base.vhdx`}); err != nil {
		t.Fatal(err)
	}
	digest := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256(data))
	}
	baseHash, childHash := digest(base), digest(child)
	history, err := imagerelease.New("win-ltsc", baseHash, strings.Repeat("a", 32), childHash)
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(root, "rolled-back.cloudos.qcow2")
	if _, err := imagebundle.Export(t.Context(), bundle, imagebundle.ExportRequest{SystemID: "win-ltsc", DefaultSlot: imagebundle.SlotV0, V0: imagebundle.Source{Path: base}, V1: &imagebundle.Source{Path: child}, Release: &history, Options: imagebundle.Options{QEMUImg: tool}}); err != nil {
		t.Fatal(err)
	}
	source := imagebundle.Source{Path: bundle}
	manifest, err := imagebundle.Preview(t.Context(), source, imagebundle.Options{})
	if err != nil {
		t.Fatal(err)
	}
	backingParent := root
	if volume := os.Getenv("OSCAPTURE_TEST_POOL_VOLUME"); volume != "" {
		backingParent, err = os.MkdirTemp(volume, "cloudos-import-test-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(backingParent); err != nil {
				t.Error(err)
			}
		})
	}
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(backingParent, "cache")}
	instance, err := catalog.ImportWindowsBundle(t.Context(), source, manifest, "回退到 V0 的系统")
	if err != nil {
		t.Fatal(err)
	}
	view, err := catalog.List()
	if err != nil || len(view.Systems) != 1 {
		t.Fatalf("after reopening catalog: %+v %v", view, err)
	}
	loaded := view.Systems[0]
	if loaded.InstanceID != instance.InstanceID || loaded.DefaultSlot != "V0" || loaded.V1Revision != 1 || len(loaded.Artifacts) != 2 || loaded.Artifacts[0].SHA256 != baseHash || loaded.Artifacts[1].SHA256 != childHash {
		t.Fatalf("lost approved default or published V1: %+v", loaded)
	}
}

func testVolume(sectors int) []byte {
	data := make([]byte, sectors*512)
	copy(data[:3], []byte{0xeb, 0x52, 0x90})
	copy(data[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(data[11:], 512)
	data[13] = 8
	binary.LittleEndian.PutUint32(data[28:], 204800)
	binary.LittleEndian.PutUint64(data[40:], uint64(sectors-1))
	binary.LittleEndian.PutUint64(data[48:], 4)
	binary.LittleEndian.PutUint64(data[56:], 8)
	binary.LittleEndian.PutUint64(data[72:], 1234)
	binary.LittleEndian.PutUint16(data[510:], 0xaa55)
	copy(data[len(data)-512:], data[:512])
	return data
}

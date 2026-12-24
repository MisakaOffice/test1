package imagebundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const fixtureDiskSize = 8 << 20

func testGUID(text string) vhdx.GUID {
	guid, err := vhdx.ParseGUID(text)
	if err != nil {
		panic(err)
	}
	return guid
}

func fixtureBase(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "base.vhdx")
	if err := vhdx.Create(path, vhdx.CreateOptions{VirtualDiskSize: fixtureDiskSize, BlockSize: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	put := func(data []byte, offset int64) {
		t.Helper()
		if _, err := file.WriteAt(data, offset); err != nil {
			t.Fatal(err)
		}
	}
	le := binary.LittleEndian
	const payloadOffset = 4 << 20
	const last = fixtureDiskSize/512 - 1
	if err := file.Truncate(payloadOffset + fixtureDiskSize); err != nil {
		t.Fatal(err)
	}
	bat := make([]byte, fixtureDiskSize/(1<<20)*8)
	for block := 0; block < len(bat)/8; block++ {
		le.PutUint64(bat[8*block:], uint64(payloadOffset+block*(1<<20))|6)
	}
	put(bat, int64(info.BATOffset))
	mbr := make([]byte, 512)
	mbr[450] = 0xee
	le.PutUint32(mbr[454:], 1)
	le.PutUint32(mbr[458:], 0xffffffff)
	le.PutUint16(mbr[510:], 0xaa55)
	put(mbr, payloadOffset)
	entries := make([]byte, 128*128)
	for index, kind := range []string{"e3c9e316-0b5c-4db8-817d-f92df00215ae", "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"} {
		entry := entries[index*128:]
		guid := testGUID(kind)
		copy(entry, guid[:])
		entry[16] = byte(index + 2)
		le.PutUint64(entry[32:], []uint64{256, 512}[index])
		le.PutUint64(entry[40:], []uint64{511, last - 33}[index])
	}
	for _, lbas := range [][3]uint64{{1, last, 2}, {last, 1, last - 32}} {
		header := make([]byte, 512)
		copy(header, "EFI PART")
		le.PutUint32(header[8:], 0x10000)
		le.PutUint32(header[12:], 92)
		le.PutUint64(header[24:], lbas[0])
		le.PutUint64(header[32:], lbas[1])
		le.PutUint64(header[40:], 34)
		le.PutUint64(header[48:], last-33)
		header[56] = 1
		le.PutUint64(header[72:], lbas[2])
		le.PutUint32(header[80:], 128)
		le.PutUint32(header[84:], 128)
		le.PutUint32(header[88:], crc32.ChecksumIEEE(entries))
		le.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		put(header, payloadOffset+int64(lbas[0])*512)
		put(entries, payloadOffset+int64(lbas[2])*512)
	}
	boot := make([]byte, 512)
	copy(boot[3:], "NTFS    ")
	le.PutUint16(boot[11:], 512)
	le.PutUint64(boot[40:], last-33-512)
	le.PutUint64(boot[72:], 0x12345)
	le.PutUint16(boot[510:], 0xaa55)
	put(boot, payloadOffset+512*512)
	return path
}

func qemuOptions(t *testing.T) Options {
	t.Helper()
	tool := os.Getenv("IMAGEBUNDLE_QEMU_IMG")
	if tool == "" {
		var err error
		tool, err = exec.LookPath("qemu-img")
		if err != nil {
			t.Skip("qemu-img unavailable; set IMAGEBUNDLE_QEMU_IMG")
		}
	}
	return Options{QEMUImg: tool}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRoundTrip(t *testing.T) {
	options := qemuOptions(t)
	for _, test := range []struct {
		name        string
		slot        Slot
		withHistory bool
	}{{"V0", SlotV0, false}, {"V1-legacy", SlotV1, false}, {"V1-release", SlotV1, true}} {
		t.Run(test.name, func(t *testing.T) {
			slot := test.slot
			dir := t.TempDir()
			base := fixtureBase(t, dir)
			baseBytes := mustRead(t, base)
			digest := sha256.Sum256(baseBytes)
			request := ExportRequest{SystemID: "win10-ltsc", DefaultSlot: slot,
				V0: Source{Reader: bytes.NewReader(baseBytes), Size: int64(len(baseBytes)), SHA256: hex.EncodeToString(digest[:])}, Options: options}
			var childBytes []byte
			if slot == SlotV1 {
				child := filepath.Join(dir, "published-child.vhdx")
				if _, err := vhdx.CreateDifferencing(base, child, vhdx.DiffOptions{AbsoluteWin32Path: `W:\CloudOS\Systems\Windows-factory\base.vhdx`}); err != nil {
					t.Fatal(err)
				}
				writeChildPayload(t, child)
				request.V1 = &Source{Path: child}
				childBytes = mustRead(t, child)
			}
			if test.withHistory {
				history, err := imagerelease.New(request.SystemID, request.V0.SHA256, strings.Repeat("1", 32), strings.Repeat("a", 64))
				if err == nil {
					childDigest := sha256.Sum256(childBytes)
					history, err = history.Append(hex.EncodeToString(childDigest[:]))
				}
				if err != nil {
					t.Fatal(err)
				}
				request.Release = &history
			}
			stages := map[Stage]int64{}
			request.Options.Progress = func(phase Stage, done, total int64) {
				if done < stages[phase] || done > total {
					t.Errorf("invalid progress %s: %d/%d", phase, done, total)
				}
				stages[phase] = done
			}
			bundle := filepath.Join(dir, "portable image.qcow2")
			manifest, err := Export(context.Background(), bundle, request)
			if err != nil {
				t.Fatal(err)
			}
			if stages[StageEncode] == 0 || stages[StageVerify] != int64(len(baseBytes)+len(childBytes)) {
				t.Fatalf("missing byte progress: %v", stages)
			}
			packed := mustRead(t, bundle)
			if len(packed) >= len(baseBytes) || binary.BigEndian.Uint32(packed[4:]) != 3 {
				t.Fatal("not a compressed QCOW2 v3 image")
			}
			input := Source{Reader: bytes.NewReader(packed), Size: int64(len(packed))}
			preview, err := Preview(context.Background(), input, options)
			if err != nil || !sameManifest(preview, manifest) || preview.DefaultSlot != slot || (preview.V1 == nil) != (slot == SlotV0) ||
				(preview.Release != nil) != test.withHistory || test.withHistory && !preview.Release.Equal(*request.Release) {
				t.Fatalf("preview: %+v, %v", preview, err)
			}
			output := filepath.Join(dir, "staged")
			if _, err := Extract(context.Background(), input, output, options); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(mustRead(t, filepath.Join(output, "base.vhdx")), baseBytes) {
				t.Fatal("V0 bytes changed")
			}
			if slot == SlotV1 && !bytes.Equal(mustRead(t, filepath.Join(output, "version-1.vhdx")), childBytes) {
				t.Fatal("V1 bytes changed")
			}
			if slot == SlotV1 {
				var streamed bytes.Buffer
				if err := ExtractTo(context.Background(), input, preview, io.Discard, &streamed, options); err != nil || !bytes.Equal(streamed.Bytes(), childBytes) {
					t.Fatalf("ExtractTo(io.Discard, V1) did not preserve V1: %v", err)
				}
				changed := preview
				changed.DefaultSlot = SlotV0
				streamed.Reset()
				if err := ExtractTo(context.Background(), input, changed, io.Discard, &streamed, options); !errors.Is(err, ErrIntegrity) || streamed.Len() != 0 {
					t.Fatalf("changed preview was accepted or data was written: %d bytes, %v", streamed.Len(), err)
				}
			}
			if _, err := Extract(context.Background(), input, output, options); !errors.Is(err, os.ErrExist) {
				t.Fatalf("expected no overwrite, got %v", err)
			}
			if _, err := Export(context.Background(), bundle, request); !errors.Is(err, os.ErrExist) {
				t.Fatalf("expected no overwrite, got %v", err)
			}
		})
	}
}

func writeChildPayload(t *testing.T, path string) {
	t.Helper()
	info, err := vhdx.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	offset := uint64(info.FileSize)
	data := bytes.Repeat([]byte{1, 9, 3, 7}, int(info.BlockSize)/4)
	if _, err := file.WriteAt(data, int64(offset)); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(binary.LittleEndian.AppendUint64(nil, offset|6), int64(info.BATOffset)+8); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(binary.LittleEndian.AppendUint64(nil, 1), int64(info.BATOffset)+16); err != nil {
		t.Fatal(err)
	}
}

func TestExtractToDiscardV0StillDetectsCorruption(t *testing.T) {
	options := qemuOptions(t)
	dir := t.TempDir()
	base := fixtureBase(t, dir)
	child := filepath.Join(dir, "v1.vhdx")
	if _, err := vhdx.CreateDifferencing(base, child, vhdx.DiffOptions{AbsoluteWin32Path: `W:\CloudOS\Boot\base.vhdx`}); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "good.qcow2")
	manifest, err := Export(context.Background(), bundle, ExportRequest{SystemID: "win10-ltsc", DefaultSlot: SlotV1,
		V0: Source{Path: base}, V1: &Source{Path: child}, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	input := Source{Path: bundle}
	preview, err := Preview(context.Background(), input, options)
	if err != nil || !sameManifest(manifest, preview) {
		t.Fatalf("preview: %v", err)
	}
	member := mustRead(t, base)
	member[6<<20] ^= 0x73
	header, size, err := rawHeader(manifest)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "tampered.qcow2")
	if err := runEncoder(context.Background(), options.QEMUImg, bad, rawView{header: header, size: size,
		members: manifest.members(), readers: []io.ReaderAt{bytes.NewReader(member), bytes.NewReader(mustRead(t, child))}}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := ExtractTo(context.Background(), Source{Path: bad}, preview, io.Discard, &output, options); !errors.Is(err, ErrIntegrity) || output.Len() != 0 {
		t.Fatalf("corrupt discarded V0 accepted or V1 written: %d bytes, %v", output.Len(), err)
	}
	staging := filepath.Join(dir, "staging")
	if _, err := Extract(context.Background(), Source{Path: bad}, staging, options); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt V0 accepted: %v", err)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging directory leaked: %v", err)
	}
}

func TestExportRejectsStaleSealAndCancellation(t *testing.T) {
	options := qemuOptions(t)
	dir := t.TempDir()
	base := fixtureBase(t, dir)
	destination := filepath.Join(dir, "out.qcow2")
	request := ExportRequest{SystemID: "win10-ltsc", DefaultSlot: SlotV0, V0: Source{Path: base, SHA256: hex.EncodeToString(make([]byte, 32))}, Options: options}
	if _, err := Export(context.Background(), destination, request); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected digest failure, got %v", err)
	}
	request.V0.SHA256 = ""
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request.Options.Progress = func(stage Stage, done, total int64) {
		if stage == StageEncode && done > 0 {
			cancel()
		}
	}
	if _, err := Export(ctx, destination, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if listing, err := os.ReadDir(dir); err != nil || len(listing) != 1 {
		t.Fatalf("temporary output leaked: %v, %v", listing, err)
	}
}

func TestOuterHeaderRejectsDependenciesSnapshotsAndDirty(t *testing.T) {
	clean := make([]byte, 5*65536)
	copy(clean, "QFI\xfb")
	be := binary.BigEndian
	be.PutUint32(clean[4:], 3)
	be.PutUint32(clean[20:], 16)
	be.PutUint64(clean[24:], 4<<20)
	be.PutUint32(clean[36:], 1)
	be.PutUint64(clean[40:], 3*65536)
	be.PutUint64(clean[48:], 65536)
	be.PutUint32(clean[56:], 1)
	be.PutUint32(clean[96:], 4)
	be.PutUint32(clean[100:], 112)
	be.PutUint64(clean[65536:], 2*65536)
	for index := range 4 {
		be.PutUint16(clean[2*65536+2*index:], 1)
	}
	for _, mutation := range []struct {
		offset int
		value  byte
	}{{7, 2}, {15, 1}, {19, 1}, {35, 1}, {63, 1}, {71, 1}, {79, 1}, {79, 2}, {79, 4}, {79, 8}, {79, 16}, {87, 1}, {95, 1}, {104, 1}, {112, 0x44}} {
		header := bytes.Clone(clean)
		header[mutation.offset] = mutation.value
		if _, err := openQCOW(context.Background(), bytes.NewReader(header), int64(len(header))); err == nil {
			t.Errorf("accepted QCOW2 at edited byte %d=%#x", mutation.offset, mutation.value)
		}
	}
	if _, err := openQCOW(context.Background(), bytes.NewReader(clean), int64(len(clean))); err != nil {
		t.Fatalf("clean header: %v", err)
	}
	be.PutUint16(clean[2*65536:], 0)
	if _, err := openQCOW(context.Background(), bytes.NewReader(clean), int64(len(clean))); !errors.Is(err, ErrFormat) {
		t.Fatalf("incorrect refcount accepted: %v", err)
	}
}

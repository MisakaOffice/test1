package linuxbundle

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func packed(t *testing.T, format Format) (Info, []byte) {
	t.Helper()
	r, inputs, _ := fixture(2)
	var out bytes.Buffer
	info, err := Pack(context.Background(), &out, format, r, inputs)
	if err != nil {
		t.Fatal(err)
	}
	return info, out.Bytes()
}

func TestQCOWMetadataIsNeverFollowed(t *testing.T) {
	_, data := packed(t, QCOW2)
	for _, offset := range []int{4, 8, 16, 20, 24, 32, 36, 40, 48, 56, 60, 64, 72, 80, 88, 96, 100, 104, block, 2 * block, 3 * block, 4 * block} {
		altered := bytes.Clone(data)
		altered[offset] ^= 0x40
		if _, err := Preview(context.Background(), bytes.NewReader(altered), int64(len(altered))); err == nil {
			t.Fatalf("accepted QCOW field %d", offset)
		}
	}
}

func TestRejectManifestAndTrailingBytes(t *testing.T) {
	info, data := packed(t, Raw)
	original, _ := json.Marshal(info.Manifest)
	for _, raw := range [][]byte{
		bytes.Replace(original, []byte(`"kernel"`), []byte(`"/tmp/kernel"`), 1), bytes.Replace(original, []byte(`"kernel"`), []byte(`"initrd"`), 1), bytes.Replace(original, []byte(`"version":1`), []byte(`"version":2,"version":1`), 1), append([]byte(`{"approved":true,`), original[1:]...), bytes.Replace(original, []byte(`"size":2222`), []byte(`"size":9223372036854775807`), 1), bytes.Replace(original, []byte(`"deflate"`), []byte(`"zstd"`), 1)} {
		altered := bytes.Clone(data)
		clear(altered[8:headerSize])
		binary.BigEndian.PutUint32(altered[8:], uint32(len(raw)))
		copy(altered[12:], raw)
		if _, err := Preview(context.Background(), bytes.NewReader(altered), int64(len(altered))); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, altered := range [][]byte{data[:len(data)-1], append(bytes.Clone(data), 0), append(bytes.Clone(data[:len(data)-1]), 1)} {
		if _, err := Preview(context.Background(), bytes.NewReader(altered), int64(len(altered))); err == nil {
			t.Fatal("accepted tail")
		}
	}
}

func TestBoundedInflaterConsumesExactlyOneStream(t *testing.T) {
	var compressed bytes.Buffer
	w, _ := flate.NewWriter(&compressed, flate.BestSpeed)
	_, _ = w.Write(bytes.Repeat([]byte("a"), 4096))
	_ = w.Close()
	good := compressed.Bytes()
	for _, tc := range []struct {
		n       int64
		payload []byte
	}{{4, good}, {4097, good}, {4096, good[:len(good)-1]}, {4096, append(bytes.Clone(good), 0)}, {4096, append(bytes.Clone(good), good...)}} {
		var out bytes.Buffer
		n := int64(len(tc.payload))
		err := inflate(context.Background(), &out, io.NewSectionReader(bytes.NewReader(tc.payload), 0, n), Member{Size: tc.n, Stored: n})
		if err == nil || int64(out.Len()) > tc.n {
			t.Fatal("inflater accepted invalid extent", tc.n, out.Len())
		}
	}
}

func TestUncompressedMemberAndTampering(t *testing.T) {
	r, inputs, _ := fixture(1)
	noise := make([]byte, inputs[0].Size)
	_, _ = rand.New(rand.NewSource(3)).Read(noise)
	inputs[0].Reader = bytes.NewReader(noise)
	var out bytes.Buffer
	info, err := Pack(context.Background(), &out, Raw, r, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if info.Manifest.Members[0].Codec != "none" {
		t.Fatal("expected raw fallback")
	}
	data := out.Bytes()
	data[headerSize] ^= 1
	if err = ExtractTo(context.Background(), bytes.NewReader(data), int64(len(data)), info.Digest, []io.Writer{io.Discard, io.Discard, io.Discard}); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = Preview(ctx, bytes.NewReader(data), int64(len(data))); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	inputs[0].Size++
	if _, err = Pack(context.Background(), io.Discard, QCOW2, r, inputs); err == nil {
		t.Fatal("short source")
	}
}

func TestSuccessorPinsLocalParentAndBase(t *testing.T) {
	parent, _ := packed(t, Raw)
	next := parent.Manifest
	next.Members = append([]Member(nil), next.Members...)
	next.Release.Revision++
	next.Release.ParentSHA256 = parent.HexDigest()
	next.Members[4].SHA256 = strings.Repeat("c", 64)
	if err := CheckSuccessor(parent.Manifest, next); err != nil {
		t.Fatal(err)
	}
	next.Members[0].SHA256 = strings.Repeat("d", 64)
	if CheckSuccessor(parent.Manifest, next) == nil {
		t.Fatal("changed V0")
	}
	next.Members[0] = parent.Manifest.Members[0]
	next.Release.ParentSHA256 = strings.Repeat("e", 64)
	if CheckSuccessor(parent.Manifest, next) == nil {
		t.Fatal("fork accepted")
	}
}

func TestQEMUShellInterop(t *testing.T) {
	tool := os.Getenv("LINUXBUNDLE_QEMU_IMG")
	if tool == "" {
		t.Skip("set LINUXBUNDLE_QEMU_IMG to a trusted qemu-img")
	}
	_, data := packed(t, QCOW2)
	dir := t.TempDir()
	image := filepath.Join(dir, "test.qcow2")
	if err := os.WriteFile(image, data, 0600); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(dir, "test.raw")
	for _, args := range [][]string{{"check", "-f", "qcow2", image}, {"convert", "-f", "qcow2", "-O", "raw", image, raw}} {
		if out, err := exec.Command(tool, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	want, rawData := packed(t, Raw)
	actual, err := os.ReadFile(raw)
	if err != nil || !bytes.Equal(actual, rawData) {
		t.Fatal("QEMU raw view differs", err)
	}
	if err = ExtractTo(context.Background(), bytes.NewReader(actual), int64(len(actual)), want.Digest, []io.Writer{io.Discard, io.Discard, io.Discard, io.Discard, io.Discard, io.Discard}); err != nil {
		t.Fatal(err)
	}
}

type stopWriter struct{}

func (stopWriter) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }

func TestSpoolRemovedOnError(t *testing.T) {
	dir := t.TempDir()
	r, inputs, _ := fixture(1)
	if _, err := PackIn(context.Background(), dir, stopWriter{}, QCOW2, r, inputs); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("spool leak", entries, err)
	}
}

func TestGeometryAtTableBoundaries(t *testing.T) {
	for _, clusters := range []int64{1, block / 8, block/8 + 1, block/2 - 5, block / 2, maxRaw / block} {
		g, err := shape(clusters * block)
		if err != nil {
			t.Fatal(err)
		}
		if g.l2 != ceil(clusters, block/8) || g.refs != ceil(g.metadata()+clusters, block/2) {
			t.Fatal(g)
		}
		buf := make([]byte, block)
		g.table(g.metadata()-1, buf)
		slot := (clusters - 1) % (block / 8)
		last := binary.BigEndian.Uint64(buf[8*slot:])
		want := uint64((g.metadata()+clusters-1)*block) | 1<<63
		if last != want || !zero(buf[8*(slot+1):]) {
			t.Fatal("last L2 mapping", g, last, want)
		}
	}
}

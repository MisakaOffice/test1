package distchunk

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestCDCSeparatesAlignedZeroIslandsFromNonzeroData(t *testing.T) {
	data := append(bytes.Repeat([]byte{0xa5}, MinChunkSize), make([]byte, MinChunkSize)...)
	data = append(data, bytes.Repeat([]byte{0xa5}, MinChunkSize)...)
	data = append(data, make([]byte, TargetChunkSize)...)
	data = append(data, bytes.Repeat([]byte{0xa5}, MinChunkSize+13)...)
	section := assertExactChunks(t, data)
	want := map[int64]int64{MinChunkSize: MinChunkSize, 3 * MinChunkSize: TargetChunkSize}
	for _, chunk := range section.Chunks {
		if chunk.Zero && want[chunk.Offset] == chunk.Length {
			delete(want, chunk.Offset)
		}
	}
	if len(want) != 0 {
		t.Fatalf("zero islands still share chunks with nonzero bytes: missing %v", want)
	}
}

func TestZeroAwareCDCStillReusesShiftedNonzeroRanges(t *testing.T) {
	const alignment = 4 << 10
	random := fixtureBytes(8*MaxChunkSize, 97)
	cut := 3 * MaxChunkSize
	base := make([]byte, 128)
	old := append(append(append([]byte{}, random[:cut]...), make([]byte, TargetChunkSize)...), random[cut:]...)
	target := append(append(bytes.Repeat([]byte{0x81}, alignment), old...), bytes.Repeat([]byte{0x55}, alignment)...)
	prior := mustManifest(t, sectionInput(V0, base), sectionInput(V1, old))
	next := mustManifest(t, sectionInput(V0, base), sectionInput(V1, target))
	delta, err := next.Delta(prior)
	if err != nil {
		t.Fatal(err)
	}
	if delta.ZeroBytes < MinChunkSize || delta.ReuseBytes < int64(len(random)*3/4) {
		t.Fatalf("aligned data shift defeated zero-aware CDC: zero=%d reused=%d", delta.ZeroBytes, delta.ReuseBytes)
	}
}

func TestZeroAwareCDCDoesNotReuseLegacyChunkJournal(t *testing.T) {
	data := append(bytes.Repeat([]byte{0x93}, MinChunkSize), make([]byte, TargetChunkSize)...)
	data = append(data, bytes.Repeat([]byte{0x93}, MinChunkSize)...)
	modern := mustManifest(t, sectionInput(V0, data))
	legacy := Manifest{Version: ManifestVersion, Sections: []Section{{Name: V0, Size: int64(len(data)), Digest: Sum(data), Chunks: []Chunk{{
		Block: Block{Hash: Sum(data), Length: int64(len(data))},
	}}}}}
	if err := legacy.Verify(legacy.Root()); err != nil {
		t.Fatalf("older signed manifests must remain valid: %v", err)
	}
	if modern.Root() == legacy.Root() {
		t.Fatal("changed boundaries did not identify a different manifest")
	}
	dir := t.TempDir()
	receiver, err := OpenReceiver(dir, legacy, legacy.Root())
	if err != nil {
		t.Fatal(err)
	}
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReceiver(dir, modern, modern.Root()); !errors.Is(err, ErrResumeMismatch) {
		t.Fatalf("old journal was accepted under new boundaries: %v", err)
	}
}

func TestCDCZeroIslandsKeepLegalBoundariesAroundShortData(t *testing.T) {
	const alignment = 4 << 10
	data := append(bytes.Repeat([]byte{0x82}, alignment), make([]byte, 2*MaxChunkSize+3*alignment)...)
	data = append(data, bytes.Repeat([]byte{0x82}, alignment+13)...)
	section := assertExactChunks(t, data)
	var zeroBytes int64
	for _, chunk := range section.Chunks {
		if chunk.Zero {
			if chunk.Offset%alignment != 0 || chunk.Length%alignment != 0 {
				t.Fatalf("zero island lost alignment: %+v", chunk)
			}
			zeroBytes += chunk.Length
		}
	}
	if want := int64(2*MaxChunkSize + 4*alignment - MinChunkSize); zeroBytes != want {
		t.Fatalf("zero bytes = %d, want %d (only absorb enough to satisfy minimum data chunk)", zeroBytes, want)
	}
}

func TestCDCLongAllZeroInputDoesNotBufferTheRun(t *testing.T) {
	const size = 16*MaxChunkSize + 13
	input := &boundedZeroInput{size: size}
	manifest, err := BuildManifestContext(t.Context(), SectionSource{Name: V0, Size: size, Reader: input})
	if err != nil {
		t.Fatal(err)
	}
	if err := manifest.Verify(manifest.Root()); err != nil {
		t.Fatal(err)
	}
	if input.offset != size || len(manifest.Sections[0].Chunks) != 17 {
		t.Fatalf("expected one streaming pass and max-sized zero chunks: read=%d chunks=%d", input.offset, len(manifest.Sections[0].Chunks))
	}
	for _, chunk := range manifest.Sections[0].Chunks {
		if !chunk.Zero {
			t.Fatalf("all-zero input produced nonzero chunk: %+v", chunk)
		}
	}
}

func assertExactChunks(t *testing.T, data []byte) Section {
	t.Helper()
	manifest := mustManifest(t, sectionInput(V0, data))
	if err := manifest.Verify(manifest.Root()); err != nil {
		t.Fatal(err)
	}
	section := manifest.Sections[0]
	if section.Digest != Sum(data) {
		t.Fatal("section digest changed")
	}
	for _, chunk := range section.Chunks {
		payload := data[chunk.Offset : chunk.Offset+chunk.Length]
		if Sum(payload) != chunk.Hash || chunk.Zero != bytes.Equal(payload, make([]byte, len(payload))) {
			t.Fatalf("incorrect payload description: %+v", chunk)
		}
	}
	return section
}

type boundedZeroInput struct{ size, offset int64 }

func (input *boundedZeroInput) ReadAt(output []byte, offset int64) (int, error) {
	if offset != input.offset || len(output) > 128<<10 {
		return 0, io.ErrUnexpectedEOF
	}
	count := min(int64(len(output)), input.size-offset)
	clear(output[:count])
	input.offset += count
	if count != int64(len(output)) {
		return int(count), io.EOF
	}
	return len(output), nil
}

package distchunk

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"testing"
)

func fixtureBytes(size int, seed int64) []byte {
	data := make([]byte, size)
	_, _ = rand.New(rand.NewSource(seed)).Read(data)
	return data
}

func sectionInput(name SectionName, data []byte) SectionSource {
	return SectionSource{Name: name, Size: int64(len(data)), Reader: bytes.NewReader(data)}
}

func mustManifest(t *testing.T, sources ...SectionSource) Manifest {
	t.Helper()
	manifest, err := BuildManifest(sources...)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestManifestAndTrustedSource(t *testing.T) {
	base := make([]byte, MinChunkSize+11)
	child := fixtureBytes(MaxChunkSize+17, 42)
	manifest := mustManifest(t, sectionInput(V1, child), sectionInput(V0, base))
	canonical := mustManifest(t, sectionInput(V0, base), sectionInput(V1, child))
	if manifest.Root() != canonical.Root() || manifest.Sections[0].Name != V0 || !manifest.Sections[0].Chunks[0].Zero {
		t.Fatalf("manifest is not canonical or did not mark zero data: %+v", manifest)
	}
	if manifest.Sections[1].Digest != Sum(child) {
		t.Fatal("wrong section digest")
	}
	if _, err := NewSource(manifest, Sum([]byte("wrong root")), sectionInput(V0, base), sectionInput(V1, child)); !errors.Is(err, ErrManifestMismatch) {
		t.Fatalf("unexpected root error: %v", err)
	}
	source, err := NewSource(manifest, manifest.Root(), sectionInput(V0, base), sectionInput(V1, child))
	if err != nil {
		t.Fatal(err)
	}
	chunk := manifest.Sections[1].Chunks[0]
	reader, err := source.ReadChunk(context.Background(), chunk.Hash)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !bytes.Equal(data, child[:chunk.Length]) {
		t.Fatalf("wrong source bytes: %v", err)
	}
	child[0] ^= 1
	if reader, err := source.ReadChunk(context.Background(), chunk.Hash); reader != nil || !errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt source exposed bytes: %v, %v", reader, err)
	}
	manifest.Sections[1].Chunks[0].Offset++
	if err := manifest.Verify(manifest.Root()); err == nil {
		t.Fatal("accepted a manifest with a gap")
	}
}

func TestContentDefinedDeltaAfterRearrangement(t *testing.T) {
	base := make([]byte, 128)
	old := fixtureBytes(24*MaxChunkSize, 43)
	cut := len(old) / 3
	target := append([]byte(nil), old[cut:]...)
	target = append(target, fixtureBytes(12347, 44)...)
	target = append(target, old[:cut]...)
	oldManifest := mustManifest(t, sectionInput(V0, base), sectionInput(V1, old))
	targetManifest := mustManifest(t, sectionInput(V0, base), sectionInput(V1, target))
	delta, err := targetManifest.Delta(oldManifest)
	if err != nil {
		t.Fatal(err)
	}
	fixed := make(map[Hash]bool)
	for offset := 0; offset < len(old); offset += 1 << 20 {
		fixed[Sum(old[offset:min(offset+1<<20, len(old))])] = true
	}
	var fixedBytes int64
	for offset := 0; offset < len(target); offset += 1 << 20 {
		end := min(offset+1<<20, len(target))
		if !fixed[Sum(target[offset:end])] {
			fixedBytes += int64(end - offset)
		}
	}
	if delta.DownloadBytes <= 0 || delta.DownloadBytes >= fixedBytes/4 || delta.ZeroBytes != int64(len(base)) || delta.DownloadBytes+delta.ReuseBytes != int64(len(target)) {
		t.Fatalf("unexpected delta: download=%d fixed=%d reused=%d zero=%d", delta.DownloadBytes, fixedBytes, delta.ReuseBytes, delta.ZeroBytes)
	}
}

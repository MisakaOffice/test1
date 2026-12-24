//go:build linux || windows

package distchunk

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestReceiverMaterializesZeroChunksWithoutFetching(t *testing.T) {
	ctx := t.Context()
	data := append(bytes.Repeat([]byte{0xa5}, MinChunkSize), make([]byte, 6*MaxChunkSize)...)
	data = append(data, bytes.Repeat([]byte{0xb6}, MinChunkSize)...)
	input := sectionInput(V0, data)
	manifest := mustManifest(t, input)
	from, err := NewSource(manifest, manifest.Root(), input)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest)
	path := filepath.Join(dir, candidateNames[0])
	zeroHash := Sum(data[MinChunkSize : MinChunkSize+MaxChunkSize])
	before := allocatedCandidateBytes(t, path)
	if err := receiver.Receive(ctx, func(ctx context.Context, hash Hash) (io.ReadCloser, error) {
		if hash == zeroHash {
			t.Fatal("synthetic zero block fetched from the network")
		}
		return from.ReadChunk(ctx, hash)
	}, nil); err != nil {
		t.Fatal(err)
	}
	assertCandidate(t, receiver, V0, data)
	if progress := receiver.Progress(); progress.ZeroBytes != 6*MaxChunkSize || progress.DownloadBytes != 2*MinChunkSize {
		t.Fatalf("unexpected zero/network coverage: %+v", progress)
	}
	after := allocatedCandidateBytes(t, path)
	t.Logf("candidate: %d logical bytes, %d allocated before Receive, %d allocated after", len(data), before, after)
}

func TestReceiverRepairsPollutedZeroChunks(t *testing.T) {
	for _, scenario := range []string{"resume-marked", "resume-pending", "same-open"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			data := append(make([]byte, TargetChunkSize), bytes.Repeat([]byte{0xb6}, MinChunkSize)...)
			input := sectionInput(V0, data)
			manifest := mustManifest(t, input)
			dir := t.TempDir()
			receiver := openFixture(t, dir, manifest)
			interrupted := errors.New("interrupted after zero chunk")
			if scenario != "resume-pending" {
				err := receiver.Receive(ctx, func(context.Context, Hash) (io.ReadCloser, error) { return nil, interrupted }, nil)
				if !errors.Is(err, interrupted) || receiver.Progress().ZeroBytes != TargetChunkSize {
					t.Fatalf("did not journal zero chunk before interruption: %+v, %v", receiver.Progress(), err)
				}
			}
			if scenario != "same-open" {
				if err := receiver.Close(); err != nil {
					t.Fatal(err)
				}
			}
			file, err := os.OpenFile(filepath.Join(dir, candidateNames[0]), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = file.WriteAt([]byte{0x9a}, TargetChunkSize/2)
			if err := errors.Join(err, file.Close()); err != nil {
				t.Fatal(err)
			}
			if scenario != "same-open" {
				receiver = openFixture(t, dir, manifest)
				if progress := receiver.Progress(); progress.ResumedBytes != 0 || progress.VerifiedBytes != 0 {
					t.Fatalf("recovered polluted zero extent: %+v", progress)
				}
			}
			from, err := NewSource(manifest, manifest.Root(), input)
			if err != nil {
				t.Fatal(err)
			}
			if err := receiver.Receive(ctx, from.ReadChunk, nil); err != nil {
				t.Fatal(err)
			}
			if scenario == "same-open" {
				if err := receiver.Verify(ctx); !errors.Is(err, ErrIntegrity) {
					t.Fatalf("did not detect post-journal corruption: %v", err)
				}
				if err := receiver.Receive(ctx, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			assertCandidate(t, receiver, V0, data)
		})
	}
}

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

func openFixture(t *testing.T, dir string, manifest Manifest, sealed ...SealedSection) *Receiver {
	t.Helper()
	receiver, err := OpenReceiver(dir, manifest, manifest.Root(), sealed...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receiver.Close() })
	return receiver
}

type cancelAfterCheckpoint struct {
	context.Context
	receiver *Receiver
	cancel   context.CancelFunc
}

func (ctx cancelAfterCheckpoint) Err() error {
	if ctx.receiver.Progress().VerifiedBytes > 0 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestPauseDuringRepeatedZeroBlockCreatesPartialCheckpoint(t *testing.T) {
	data := make([]byte, 24<<20)
	manifest := mustManifest(t, SectionSource{Name: V0, Size: int64(len(data)), Reader: bytes.NewReader(data)})
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest)
	life, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := receiver.Receive(cancelAfterCheckpoint{life, receiver, cancel}, nil, nil)
	progress := receiver.Progress()
	if !errors.Is(err, context.Canceled) || progress.VerifiedBytes == 0 || progress.VerifiedBytes >= int64(len(data)) {
		t.Fatalf("pause waited for the whole zero run: progress=%+v err=%v", progress, err)
	}
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	resumed := openFixture(t, dir, manifest)
	if resumed.Progress().ResumedBytes != progress.VerifiedBytes {
		t.Fatal("lost durable checkpoint")
	}
	if err := resumed.Receive(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := resumed.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReceiverResumesAndRelaysVerifiedChunks(t *testing.T) {
	ctx := context.Background()
	base := fixtureBytes(MaxChunkSize+77, 10)
	manifest := mustManifest(t, sectionInput(V0, base))
	origin, err := NewSource(manifest, manifest.Root(), sectionInput(V0, base))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest)
	interrupted := errors.New("peer left")
	first := manifest.Sections[0].Chunks[0]
	if _, err := receiver.ReadChunk(ctx, first.Hash); !errors.Is(err, ErrChunkUnavailable) {
		t.Fatalf("missing chunk is relayable: %v", err)
	}
	err = receiver.Receive(ctx, func(ctx context.Context, hash Hash) (io.ReadCloser, error) {
		if hash == first.Hash {
			return origin.ReadChunk(ctx, hash)
		}
		if progress := receiver.Progress(); progress.VerifiedBytes != first.Length || progress.Verified {
			t.Fatalf("wrong in-flight progress: %+v", progress)
		}
		reader, err := receiver.ReadChunk(ctx, first.Hash)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || !bytes.Equal(data, base[:first.Length]) {
			t.Fatalf("wrong relay data: %v", err)
		}
		return nil, interrupted
	}, nil)
	if !errors.Is(err, interrupted) {
		t.Fatalf("want interruption, got %v", err)
	}
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	other := mustManifest(t, sectionInput(V0, []byte("other target")))
	if _, err := OpenReceiver(dir, other, other.Root()); !errors.Is(err, ErrResumeMismatch) {
		t.Fatalf("rebound old progress: %v", err)
	}
	receiver = openFixture(t, dir, manifest)
	if progress := receiver.Progress(); progress.ResumedBytes != first.Length {
		t.Fatalf("did not retain durable chunk: %+v", progress)
	}
	err = receiver.Receive(ctx, func(ctx context.Context, hash Hash) (io.ReadCloser, error) {
		if hash == first.Hash {
			t.Fatal("downloaded a durable block again")
		}
		return origin.ReadChunk(ctx, hash)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := receiver.SectionPath(V0); ok || receiver.Progress().Verified {
		t.Fatal("exposed an unverified candidate")
	}
	assertCandidate(t, receiver, V0, base)
}

func TestReceiverRecoversCorruptionAndRejectsBadFetches(t *testing.T) {
	ctx := context.Background()
	base := fixtureBytes(2*MaxChunkSize+10, 11)
	manifest := mustManifest(t, sectionInput(V0, base))
	origin, err := NewSource(manifest, manifest.Root(), sectionInput(V0, base))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest)
	bad := manifest.Sections[0].Chunks[0]
	for _, data := range [][]byte{base[:bad.Length-1], append(bytes.Clone(base[:bad.Length]), 0), make([]byte, bad.Length)} {
		err := receiver.Receive(ctx, func(context.Context, Hash) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}, nil)
		if !errors.Is(err, ErrIntegrity) || receiver.Progress().VerifiedBytes != 0 {
			t.Fatalf("bad stream advanced durable progress: %v, %+v", err, receiver.Progress())
		}
	}
	if err := receiver.Receive(ctx, origin.ReadChunk, nil); err != nil {
		t.Fatal(err)
	}
	assertCandidate(t, receiver, V0, base)
	path, _ := receiver.SectionPath(V0)
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{base[0] ^ 1}, 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	receiver = openFixture(t, dir, manifest)
	if progress := receiver.Progress(); progress.ResumedBytes != int64(len(base))-bad.Length {
		t.Fatalf("wrong corruption recovery progress: %+v", progress)
	}
	if _, err := receiver.ReadChunk(ctx, bad.Hash); !errors.Is(err, ErrChunkUnavailable) {
		t.Fatalf("corrupt stored chunk became relayable: %v", err)
	}
	fetched := 0
	if err := receiver.Receive(ctx, func(ctx context.Context, hash Hash) (io.ReadCloser, error) {
		fetched++
		if hash != bad.Hash {
			t.Fatal("fetched a healthy block")
		}
		return origin.ReadChunk(ctx, hash)
	}, nil); err != nil || fetched != 1 {
		t.Fatalf("wrong recovery payload: %d, %v", fetched, err)
	}
	assertCandidate(t, receiver, V0, base)
}

type unreadableSection struct{ testing *testing.T }

func (reader unreadableSection) ReadAt([]byte, int64) (int, error) {
	reader.testing.Fatal("read sealed V0 on the normal update path")
	return 0, io.EOF
}

func TestReceiverSkipsSealedV0AndVerifiesLocalReuse(t *testing.T) {
	ctx := context.Background()
	base := fixtureBytes(1024, 12)
	child := fixtureBytes(2048, 13)
	manifest := mustManifest(t, sectionInput(V0, base), sectionInput(V1, child))
	sealed := SealedSection{SectionSource: SectionSource{Name: V0, Size: int64(len(base)), Reader: unreadableSection{t}}, Digest: Sum(base)}
	plan, err := PlanReceive(manifest, manifest.Root(), sealed)
	if err != nil || plan.CandidateBytes != int64(len(child)) || plan.JournalBytes <= 0 || len(plan.Sections) != 1 || plan.Sections[0] != V1 {
		t.Fatalf("wrong sealed V0 staging plan: %+v, %v", plan, err)
	}
	delta, err := plan.Delta()
	if err != nil || delta.DownloadBytes != int64(len(child)) || delta.ReuseBytes != int64(len(base)) {
		t.Fatalf("wrong sealed V0 transfer plan: %+v, %v", delta, err)
	}
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest, sealed)
	if err := receiver.Receive(ctx, func(context.Context, Hash) (io.ReadCloser, error) {
		t.Fatal("downloaded a locally available block")
		return nil, ErrChunkUnavailable
	}, func(_ context.Context, hash Hash) (io.ReadCloser, error) {
		if hash != Sum(child) {
			t.Fatal("requested sealed V0")
		}
		return io.NopCloser(bytes.NewReader(child)), nil
	}); err != nil {
		t.Fatal(err)
	}
	assertCandidate(t, receiver, V1, child)
	if _, ok := receiver.SectionPath(V0); ok {
		t.Fatal("sealed V0 unexpectedly staged")
	}
	progress := receiver.Progress()
	if progress.SealedBytes != int64(len(base)) || progress.ReusedBytes != int64(len(child)) || progress.DownloadBytes != 0 {
		t.Fatalf("wrong reuse progress: %+v", progress)
	}
	if _, err := os.Stat(filepath.Join(dir, "base.vhdx")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sealed V0 created a stage file: %v", err)
	}
}

func TestReceiverDeduplicatesGloballyAndRequiresSectionDigest(t *testing.T) {
	data := fixtureBytes(32000, 14)
	manifest := mustManifest(t, sectionInput(V0, data), sectionInput(V1, data))
	delta, err := manifest.Delta()
	if err != nil || len(delta.Missing) != 1 || delta.DownloadBytes != int64(len(data)) {
		t.Fatalf("global duplicate planned twice: %+v, %v", delta, err)
	}
	manifest.Sections[1].Digest = Sum([]byte("not the section"))
	receiver := openFixture(t, t.TempDir(), manifest)
	fetched := 0
	if err := receiver.Receive(context.Background(), func(context.Context, Hash) (io.ReadCloser, error) {
		fetched++
		return io.NopCloser(bytes.NewReader(data)), nil
	}, nil); err != nil || fetched != 1 {
		t.Fatalf("wrong deduplication: %d, %v", fetched, err)
	}
	if err := receiver.Verify(context.Background()); !errors.Is(err, ErrIntegrity) || receiver.Progress().Verified {
		t.Fatalf("accepted wrong section digest: %v", err)
	}
}

func TestReceiverExclusiveJournalAndDamagedBitmap(t *testing.T) {
	ctx := t.Context()
	data := fixtureBytes(MaxChunkSize+31, 15)
	manifest := mustManifest(t, sectionInput(V0, data))
	origin, err := NewSource(manifest, manifest.Root(), sectionInput(V0, data))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest)
	if _, err := OpenReceiver(dir, manifest, manifest.Root()); !errors.Is(err, ErrReceiverBusy) {
		t.Fatalf("opened a concurrent writer: %v", err)
	}
	if err := receiver.Receive(ctx, origin.ReadChunk, nil); err != nil {
		t.Fatal(err)
	}
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, journalName), journalHeaderSize); err != nil {
		t.Fatal(err)
	}
	receiver = openFixture(t, dir, manifest)
	if len(receiver.Missing()) != 0 || receiver.Progress().ResumedBytes != int64(len(data)) {
		t.Fatalf("could not reconstruct bitmap: %+v", receiver.Progress())
	}
	assertCandidate(t, receiver, V0, data)
}

func TestReceiverRejectsHardLinkedCandidates(t *testing.T) {
	manifest := mustManifest(t, sectionInput(V0, []byte("target base")))
	dir := t.TempDir()
	receiver := openFixture(t, dir, manifest)
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	outOfScope := filepath.Join(t.TempDir(), "protected.vhdx")
	if err := os.WriteFile(outOfScope, []byte("protected data"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "base.vhdx")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outOfScope, path); err != nil {
		t.Skipf("hard links unsupported: %v", err)
	}
	if reopened, err := OpenReceiver(dir, manifest, manifest.Root()); err == nil {
		_ = reopened.Close()
		t.Fatal("accepted a candidate linking to data outside staging")
	}
	if data, err := os.ReadFile(outOfScope); err != nil || string(data) != "protected data" {
		t.Fatalf("changed file outside staging: %q, %v", data, err)
	}
}

func TestReceiverDeltaIndexesOnlyChangedSection(t *testing.T) {
	ctx := t.Context()
	base := fixtureBytes(100, 17)
	old := fixtureBytes(4*MaxChunkSize, 18)
	child := append(bytes.Clone(old), fixtureBytes(2*MinChunkSize, 19)...)
	target := mustManifest(t, sectionInput(V0, base), sectionInput(V1, child))
	origin, err := NewSource(target, target.Root(), sectionInput(V0, base), sectionInput(V1, child))
	if err != nil {
		t.Fatal(err)
	}
	oldInput := sectionInput(V1, old)
	oldSection, err := BuildSection(ctx, oldInput)
	if err != nil {
		t.Fatal(err)
	}
	sealed := SealedSection{SectionSource: SectionSource{Name: V0, Size: int64(len(base)), Reader: unreadableSection{t}}, Digest: Sum(base)}
	local := Manifest{Version: ManifestVersion, Sections: []Section{target.Sections[0], oldSection}}
	reuse, err := NewSource(local, local.Root(), oldInput)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PlanReceive(target, target.Root(), sealed)
	if err != nil {
		t.Fatal(err)
	}
	delta, err := plan.Delta(local)
	if err != nil || delta.DownloadBytes <= 0 || delta.DownloadBytes >= int64(len(child))/2 {
		t.Fatalf("unexpected delta: %+v, %v", delta, err)
	}
	receiver := openFixture(t, t.TempDir(), target, sealed)
	if err := receiver.Receive(ctx, origin.ReadChunk, reuse.ReadChunk); err != nil {
		t.Fatal(err)
	}
	progress := receiver.Progress()
	if progress.DownloadBytes != delta.DownloadBytes || progress.ReusedBytes+progress.SealedBytes != delta.ReuseBytes {
		t.Fatalf("planned and actual progress differ: %+v, %+v", delta, progress)
	}
	assertCandidate(t, receiver, V1, child)
}

func assertCandidate(t *testing.T, receiver *Receiver, name SectionName, expected []byte) {
	t.Helper()
	if err := receiver.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	path, ok := receiver.SectionPath(name)
	if !ok {
		t.Fatal("missing verified candidate")
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, expected) {
		t.Fatalf("candidate differs from source: %v", err)
	}
}

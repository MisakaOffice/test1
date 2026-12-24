package lanservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

func TestResumeProgressCountsOnlyRehashedStagingAcrossPairedTasks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const chunk = distchunk.MinChunkSize
	base := bytes.Repeat([]byte{0x11}, chunk)
	good := bytes.Repeat([]byte{0x22}, chunk)
	corrupt := bytes.Repeat([]byte{0x33}, chunk)
	fresh := bytes.Repeat([]byte{0x44}, chunk)
	zeros := make([]byte, chunk)
	child := bytes.Join([][]byte{good, zeros, corrupt, zeros, fresh, zeros, base}, nil)
	sources := imagebundle.ExportRequest{
		V0: imagebundle.Source{Reader: bytes.NewReader(base), Size: int64(len(base)), SHA256: distchunk.Sum(base).String()},
		V1: &imagebundle.Source{Reader: bytes.NewReader(child), Size: int64(len(child)), SHA256: distchunk.Sum(child).String()},
	}
	chunks, err := distchunk.BuildManifest(elements(sources)...)
	if err != nil {
		t.Fatal(err)
	}
	history, err := imagerelease.New("resume-fixture", sources.V0.SHA256, "11111111111111111111111111111111", sources.V1.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	image := imagebundle.Manifest{SystemID: "resume-fixture", Release: &history,
		V0: imagebundle.Member{Slot: imagebundle.SlotV0, SHA256: sources.V0.SHA256, Size: sources.V0.Size},
		V1: &imagebundle.Member{Slot: imagebundle.SlotV1, SHA256: sources.V1.SHA256, Size: sources.V1.Size},
	}
	backend := &resumeProgressBackend{image: image, sources: sources, scratch: t.TempDir(), installing: make(chan struct{}), finish: make(chan struct{})}
	staged, err := distchunk.OpenReceiverContext(ctx, backend.scratch, chunks, chunks.Root(), distchunk.SealedSection{
		SectionSource: elements(sources)[0], Digest: chunks.Sections[0].Digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := errors.New("intentional checkpoint")
	err = staged.Receive(ctx, func(_ context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		switch hash {
		case distchunk.Sum(good):
			return io.NopCloser(bytes.NewReader(good)), nil
		case distchunk.Sum(corrupt):
			return io.NopCloser(bytes.NewReader(corrupt)), nil
		default:
			return nil, checkpoint
		}
	}, nil)
	if closeErr := staged.Close(); !errors.Is(err, checkpoint) || closeErr != nil {
		t.Fatalf("save checkpoint: receive=%v close=%v", err, closeErr)
	}
	candidate, err := os.OpenFile(filepath.Join(backend.scratch, imagebundle.V1Filename), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, damagedDownload := candidate.WriteAt([]byte{0xff}, 2*chunk)
	_, damagedReuse := candidate.WriteAt([]byte{0xff}, 6*chunk)
	if err := errors.Join(damagedDownload, damagedReuse, candidate.Close()); err != nil {
		t.Fatal(err)
	}
	leaf := relayNode(t, "resume-receiver", nil)
	target := leaf.Peer()
	prefix := netip.MustParsePrefix("127.0.0.0/8")
	local := summarize(backend.installedState())
	seed := &mode{ctx: ctx, prefix: prefix, local: imageSummary(image), backend: backend, view: lancontrol.Snapshot{Role: "sender"}, peers: map[string]*member{
		target.Pin: {endpoint: target, state: local, view: lancontrol.Peer{Action: "v1-only"}},
	}}
	receiver := &mode{ctx: ctx, node: leaf, prefix: prefix, local: local, backend: backend, view: lancontrol.Snapshot{Role: "receiver"}}
	defer func() { cancel(); seed.wg.Wait(); receiver.wg.Wait() }()
	handlers := seed.handlers()
	serveBlock := handlers.Block
	var requestsMu sync.Mutex
	var downloaded []string
	handlers.Block = func(ctx context.Context, peer distnet.Peer, session distnet.Session, hash string) ([]byte, error) {
		data, err := serveBlock(ctx, peer, session, hash)
		if err == nil {
			requestsMu.Lock()
			downloaded = append(downloaded, hash)
			requestsMu.Unlock()
		}
		return data, err
	}
	node, err := distnet.Start(distnet.Config{BindIP: netip.MustParseAddr("127.0.0.1"), Name: "resume-sender", Handlers: handlers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Close() })
	seed.node = node
	send := func() distnet.Invitation {
		t.Helper()
		if err := seed.send(lancontrol.Request{Peers: []string{target.Pin}, Topology: "p2p"}); err != nil {
			t.Fatal(err)
		}
		for {
			if invitations := leaf.Invitations(); len(invitations) == 1 {
				return invitations[0]
			}
			if err := wait(ctx, 10*time.Millisecond); err != nil {
				t.Fatalf("waiting for invitation: %v, sender=%+v", err, seed.snapshot())
			}
		}
	}
	invite := send()
	if err := receiver.accept(invite.ID); err != nil {
		t.Fatal(err)
	}
	awaitIndexProgress(t, ctx, backend.installing)
	assertProgress := func(phase string) {
		t.Helper()
		local := receiver.snapshot()
		remote := seed.snapshot().Peers[0]
		if local.Phase != phase || remote.Phase != phase || local.Completed != 2*chunk || remote.Completed != 2*chunk || local.Total != 2*chunk || remote.Total != 2*chunk {
			t.Fatalf("network progress or phase: local=%+v remote=%+v", local, remote)
		}
		for role, snapshot := range map[string]any{"receiver": local, "sender peer": remote} {
			if got := resumeProgressValue(t, snapshot); got != 4*chunk {
				t.Errorf("%s %s rehashed staging: got %d B, want %d B", role, phase, got, 4*chunk)
			}
		}
	}
	assertProgress("installing")
	for _, invalid := range []report{
		{Phase: "receiving", Resumed: -1},
		{Phase: "receiving", Resumed: image.V1.Size + 1},
		{Phase: "receiving", Done: 2 * chunk, Total: 2 * chunk, Resumed: image.V1.Size - chunk},
		{Phase: "heartbeat", Resumed: chunk},
	} {
		if err := leaf.SendProgress(ctx, node.Peer(), invite.Session, pack(invalid)); !errors.Is(err, distnet.ErrIntegrity) {
			t.Errorf("paired progress with invalid resume report %+v: %v", invalid, err)
		}
	}
	worse := pack(map[string]any{"phase": "receiving", "done": 0, "total": 0, "resumedBytes": chunk})
	outsider := relayNode(t, "unpaired-resume-reporter", nil)
	if err := outsider.Authorize(node.Peer(), invite.Session); err != nil {
		t.Fatal(err)
	}
	if err := outsider.SendProgress(ctx, node.Peer(), invite.Session, worse); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Errorf("unpaired resume progress: %v", err)
	}
	close(backend.finish)
	waitWireJob(t, ctx, receiver.task)
	waitWireJob(t, ctx, seed.task)
	assertProgress("done")
	requestsMu.Lock()
	if len(downloaded) != 2 || downloaded[0] != distchunk.Sum(corrupt).String() || downloaded[1] != distchunk.Sum(fresh).String() {
		t.Errorf("network should fetch only damaged and fresh chunks; got %v", downloaded)
	}
	requestsMu.Unlock()
	next := send()
	if next.Session == invite.Session {
		t.Fatal("new task reused previous pairing")
	}
	if err := leaf.SendProgress(ctx, node.Peer(), invite.Session, worse); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Errorf("previous session could update the new task: %v", err)
	}
	if got := resumeProgressValue(t, seed.snapshot().Peers[0]); got != 0 {
		t.Errorf("next sender task inherited %d resumed bytes", got)
	}
	if err := receiver.accept(next.ID); err != nil {
		t.Fatal(err)
	}
	waitWireJob(t, ctx, receiver.task)
	waitWireJob(t, ctx, seed.task)
	localDone, remoteDone := receiver.snapshot(), seed.snapshot().Peers[0]
	if localDone.Phase != "done" || remoteDone.Phase != "done" || localDone.Total != 0 || remoteDone.Total != 0 ||
		resumeProgressValue(t, localDone) != 0 || resumeProgressValue(t, remoteDone) != 0 {
		t.Fatalf("receipt-only follow-up inherited transfer or resume counts: local=%+v remote=%+v", localDone, remoteDone)
	}
}

func resumeProgressValue(t *testing.T, snapshot any) int64 {
	t.Helper()
	var progress struct {
		ResumedBytes int64 `json:"resumedBytes"`
	}
	if err := json.Unmarshal(pack(snapshot), &progress); err != nil {
		t.Fatal(err)
	}
	return progress.ResumedBytes
}

type resumeProgressBackend struct {
	Backend
	image      imagebundle.Manifest
	sources    imagebundle.ExportRequest
	scratch    string
	installing chan struct{}
	finish     chan struct{}
	installed  atomic.Bool
}

func (backend *resumeProgressBackend) installedState() factorynative.DistributionState {
	state := factorynative.DistributionState{SystemID: backend.image.SystemID, V0Digest: backend.image.V0.SHA256}
	if backend.installed.Load() {
		state.V1Digest, state.Release = backend.image.V1.SHA256, backend.image.Release
	}
	return state
}

func (backend *resumeProgressBackend) Export(_ context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	return use(backend.image, backend.sources)
}

func (backend *resumeProgressBackend) Preview(context.Context, imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	preview := factorynative.DistributionPreview{State: backend.installedState(), Token: "fixture", CanInstall: true}
	if preview.State.Release != nil {
		preview.Action = "synced"
	}
	return preview, nil
}

func (backend *resumeProgressBackend) Stage(_ context.Context, _ imagebundle.Manifest, _ string, use factorynative.DistributionUse) error {
	return use(factorynative.DistributionScratch{Path: backend.scratch, FreeBytes: 64 << 20, Sources: &imagebundle.ExportRequest{V0: backend.sources.V0}})
}

func (backend *resumeProgressBackend) Install(ctx context.Context, manifest imagebundle.Manifest, _ string) (factorynative.DistributionReceipt, error) {
	if !backend.installed.Load() {
		close(backend.installing)
		select {
		case <-backend.finish:
		case <-ctx.Done():
			return factorynative.DistributionReceipt{}, ctx.Err()
		}
		backend.installed.Store(true)
	}
	summary := imageSummary(manifest)
	return factorynative.DistributionReceipt{Bootable: true, SystemID: summary.System, V0Digest: summary.Base, V1Digest: summary.Child,
		ReleaseID: summary.Head, Revision: summary.Revision, ManifestHash: distchunk.Sum(pack([]any{"cloudos/distribution-manifest/v1", manifest})).String()}, nil
}

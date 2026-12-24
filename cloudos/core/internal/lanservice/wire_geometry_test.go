package lanservice

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

func TestLargeReleasePreviewManifestAndReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("large signed manifest round trip")
	}
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	prefix := netip.MustParsePrefix("127.0.0.0/8")
	leaf := relayNode(t, "synthetic-receiver", nil)
	image, chunks, block := releaseWireFixture(t)
	doc := delivery{Version: 1, Image: image, Chunks: chunks, Topology: "p2p", Roster: []distnet.Peer{leaf.Peer()}}
	for len(doc.Roster) < 128 {
		index := len(doc.Roster)
		doc.Roster = append(doc.Roster, distnet.Peer{
			Name: strings.Repeat("<", 128), Address: fmt.Sprintf("127.0.0.%d:45836", index+1),
			Pin: distchunk.Sum([]byte(fmt.Sprintf("synthetic peer %d", index))).String(),
		})
	}
	if err := doc.validate(leaf.Peer(), prefix); err != nil {
		t.Fatal(err)
	}
	seed := &mode{view: lancontrol.Snapshot{Role: "sender"}, peers: map[string]*member{
		leaf.Peer().Pin: {view: lancontrol.Peer{Phase: "waiting"}},
	}}
	node, err := distnet.Start(distnet.Config{BindIP: netip.MustParseAddr("127.0.0.1"), Name: "synthetic-sender", Handlers: seed.handlers()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Close() })
	payload := pack(doc)
	signed, err := node.SignManifest(payload)
	if err != nil {
		t.Fatalf("production wire limit rejected %d bytes: %v", len(payload), err)
	}
	summary := imageSummary(image)
	offer := previewInfo{Target: summary, BaseBytes: image.V0.Size, ChildBytes: image.V1.Size, Topology: doc.Topology}
	installEntered, installAllowed := make(chan struct{}), make(chan struct{})
	receipt := factorynative.DistributionReceipt{
		SystemID: summary.System, ManifestHash: distchunk.Sum(pack([]any{"cloudos/distribution-manifest/v1", image})).String(),
		V0Digest: summary.Base, V1Digest: summary.Child, ReleaseID: summary.Head, Revision: summary.Revision, Bootable: true,
	}
	synced := factorynative.DistributionState{SystemID: summary.System, V0Digest: summary.Base, V1Digest: summary.Child, Release: image.Release}
	backend := &wireSyncedBackend{
		state: synced, receipt: receipt, installEntered: installEntered, installAllowed: installAllowed,
	}
	receiver := &mode{ctx: ctx, node: leaf, prefix: prefix, view: lancontrol.Snapshot{Role: "receiver"}, backend: backend}
	defer func() { stop(); receiver.wg.Wait() }()
	blkHash := distchunk.Sum(block)
	for _, wrongPreview := range []bool{true, false} {
		advertised := offer
		if wrongPreview {
			advertised.ChildBytes++
		}
		session := distnet.Session{ID: fmt.Sprintf("synthetic-r3-preview-mismatch-%t", wrongPreview), ManifestSHA256: distchunk.Sum(payload).String(), Preview: string(pack(advertised))}
		seed.mu.Lock()
		seed.peers[leaf.Peer().Pin].view.Phase = "waiting"
		seed.task = &job{ctx: ctx, document: doc, signed: signed, session: session, selected: map[string]bool{leaf.Peer().Pin: true}}
		seed.task.read = func(_ context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
			if hash != blkHash {
				return nil, distchunk.ErrChunkUnavailable
			}
			return io.NopCloser(bytes.NewReader(block)), nil
		}
		seed.mu.Unlock()
		invitation, err := node.Invite(ctx, leaf.Peer(), session)
		if err != nil {
			t.Fatal(err)
		}
		receiver.mu.Lock()
		receiver.local = brief{System: summary.System, Empty: true}
		receiver.mu.Unlock()
		offers := receiver.snapshot().Offers
		if len(offers) != 1 || offers[0].ID != invitation.ID || offers[0].Fingerprint != node.Peer().Pin || offers[0].Revision != 3 ||
			offers[0].Action != "full" || offers[0].Total != advertised.BaseBytes+advertised.ChildBytes {
			t.Fatalf("first-install invitation preview: %+v", offers)
		}
		receiver.mu.Lock()
		r2 := image.Release.Records[1]
		receiver.local = brief{System: summary.System, Base: summary.Base, Child: r2.V1Digest, Head: r2.ID, Line: r2.LineageID, Revision: r2.Revision}
		receiver.mu.Unlock()
		offers = receiver.snapshot().Offers
		if len(offers) != 1 || offers[0].Action != "delta" || offers[0].Behind != 1 || offers[0].Total != advertised.ChildBytes {
			t.Fatalf("r2-to-r3 invitation preview: %+v", offers)
		}
		receiver.mu.Lock()
		receiver.local = summarize(synced)
		receiver.mu.Unlock()
		if _, err := leaf.FetchManifest(ctx, node.Peer(), session, node.Peer().Pin); !errors.Is(err, distnet.ErrUnauthorized) {
			t.Fatalf("manifest before local consent: %v", err)
		}
		started := time.Now()
		if err := receiver.accept(invitation.ID); err != nil {
			t.Fatal(err)
		}
		for {
			state, err := node.PairingStatus(ctx, invitation)
			if err != nil {
				t.Fatal(err)
			}
			if state == distnet.Accepted {
				break
			}
			if err := wait(ctx, 10*time.Millisecond); err != nil {
				t.Fatal(err)
			}
		}
		if wrongPreview {
			waitWireJob(t, ctx, receiver.task)
			if view := receiver.snapshot(); view.Phase != "failed" || !strings.Contains(view.Message, "已确认的邀请与已签名清单不匹配") {
				t.Fatalf("accepted preview disagreed with body: %+v", view)
			}
			if backend.previews != 0 {
				t.Fatal("mismatched preview reached the native backend")
			}
			continue
		}
		select {
		case <-installEntered:
		case <-receiver.task.done:
			t.Fatalf("signed manifest did not reach install: %+v", receiver.snapshot())
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		t.Logf("V0=%d B V1=%d B, %d chunks, %d receivers: manifest=%d B, signed body=%d B, preview=%d B, receipt=%d B; consent to install callback: %s",
			image.V0.Size, image.V1.Size, len(chunks.Sections[0].Chunks)+len(chunks.Sections[1].Chunks), len(doc.Roster), len(payload),
			len(signed.Bytes)+len(signed.PublicKey)+len(signed.Signature), len(session.Preview), len(pack(receipt)), time.Since(started))
		if got, err := leaf.FetchBlock(ctx, node.Peer(), session, blkHash.String()); err != nil || !bytes.Equal(got, block) {
			t.Fatalf("independent %d-byte content block: got %d B, %v", len(block), len(got), err)
		}
		wrong := receipt
		wrong.ManifestHash = session.ManifestSHA256
		if err := leaf.SendReceipt(ctx, node.Peer(), session, pack(wrong)); !errors.Is(err, distnet.ErrIntegrity) {
			t.Fatalf("receipt bound to delivery instead of native manifest: %v", err)
		}
		wrong = receipt
		wrong.Bootable = false
		if err := leaf.SendReceipt(ctx, node.Peer(), session, pack(wrong)); !errors.Is(err, distnet.ErrIntegrity) {
			t.Fatalf("non-bootable receipt accepted: %v", err)
		}
		seed.mu.Lock()
		phase := seed.peers[leaf.Peer().Pin].view.Phase
		seed.mu.Unlock()
		if phase != "installing" {
			t.Fatalf("sender must not mark done before the install callback returns: phase=%q", phase)
		}
		close(installAllowed)
		waitWireJob(t, ctx, receiver.task)
		seed.mu.Lock()
		peer := *seed.peers[leaf.Peer().Pin]
		seed.mu.Unlock()
		if view := receiver.snapshot(); view.Phase != "done" || peer.view.Phase != "done" || peer.state != summary {
			t.Fatalf("receipt did not complete both ends: receiver=%+v sender peer=%+v", view, peer)
		}
	}
}

func waitWireJob(t *testing.T, ctx context.Context, current *job) {
	t.Helper()
	select {
	case <-current.done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type wireSyncedBackend struct {
	Backend
	state          factorynative.DistributionState
	receipt        factorynative.DistributionReceipt
	previews       int
	installEntered chan<- struct{}
	installAllowed <-chan struct{}
}

func (backend *wireSyncedBackend) Preview(_ context.Context, manifest imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	backend.previews++
	if manifest.Release == nil || !manifest.Release.Equal(*backend.state.Release) {
		return factorynative.DistributionPreview{}, errors.New("fixture received the wrong release history")
	}
	return factorynative.DistributionPreview{State: backend.state, Action: "synced", CanInstall: true}, nil
}

func (backend *wireSyncedBackend) Install(ctx context.Context, _ imagebundle.Manifest, _ string) (factorynative.DistributionReceipt, error) {
	close(backend.installEntered)
	select {
	case <-backend.installAllowed:
		return backend.receipt, nil
	case <-ctx.Done():
		return factorynative.DistributionReceipt{}, ctx.Err()
	}
}

func releaseWireFixture(t *testing.T) (imagebundle.Manifest, distchunk.Manifest, []byte) {
	t.Helper()
	const (
		baseSize  = 38_658_899_968
		childSize = 1_197_473_792
		virtual   = 36 << 30
		baseStart = 512 << 10
		diskID    = "F0000000-0000-4000-8000-000000000001"
		baseGUID  = "F0000000-0000-4000-8000-000000000002"
	)
	baseHash := distchunk.Sum([]byte("synthetic base"))
	childHash := distchunk.Sum([]byte("synthetic r3"))
	system := strings.Repeat("s", 64)
	history, err := imagerelease.New(system, baseHash.String(), strings.Repeat("a", 32), distchunk.Sum([]byte("synthetic r1")).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, digest := range []distchunk.Hash{distchunk.Sum([]byte("synthetic r2")), childHash} {
		history, err = history.Append(digest.String())
		if err != nil {
			t.Fatal(err)
		}
	}
	image := imagebundle.Manifest{Version: imagebundle.Version, DefaultSlot: imagebundle.SlotV1, SystemID: system, Release: &history,
		V0: imagebundle.Member{Slot: imagebundle.SlotV0, Offset: baseStart, Size: baseSize, VirtualSize: virtual,
			SHA256: baseHash.String(), VirtualDiskID: diskID, DataWriteGUID: baseGUID, FileWriteGUID: "F0000000-0000-4000-8000-000000000003"},
		V1: &imagebundle.Member{Slot: imagebundle.SlotV1, Offset: (baseStart + baseSize + imagebundle.Alignment - 1) &^ (imagebundle.Alignment - 1), Size: childSize, VirtualSize: virtual,
			SHA256: childHash.String(), VirtualDiskID: diskID, ParentDataGUID: baseGUID, DataWriteGUID: "F0000000-0000-4000-8000-000000000004", FileWriteGUID: "F0000000-0000-4000-8000-000000000005"},
	}
	block := bytes.Repeat([]byte{0x53}, distchunk.MaxChunkSize)
	blockHash := distchunk.Sum(block)
	zeroHash := distchunk.Sum(make([]byte, distchunk.MinChunkSize))
	sections := []distchunk.Section{{Name: distchunk.V0, Size: baseSize, Digest: baseHash}, {Name: distchunk.V1, Size: childSize, Digest: childHash}}
	for index := range sections {
		section := &sections[index]
		section.Chunks = make([]distchunk.Chunk, 0, (section.Size+distchunk.MinChunkSize-1)/distchunk.MinChunkSize)
		for offset := int64(0); offset < section.Size; {
			length := min(int64(distchunk.MinChunkSize), section.Size-offset)
			var input [16]byte
			binary.LittleEndian.PutUint64(input[:8], uint64(index))
			binary.LittleEndian.PutUint64(input[8:], uint64(offset))
			hash := distchunk.Sum(input[:])
			zero := index == 0 && offset == 0
			if zero {
				hash = zeroHash
			}
			if index == 1 && offset == 0 {
				hash, length = blockHash, int64(len(block))
			}
			section.Chunks = append(section.Chunks, distchunk.Chunk{Block: distchunk.Block{Hash: hash, Length: length}, Offset: offset, Zero: zero})
			offset += length
		}
	}
	return image, distchunk.Manifest{Version: distchunk.ManifestVersion, Sections: sections}, block
}

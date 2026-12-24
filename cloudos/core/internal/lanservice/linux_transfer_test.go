package lanservice

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxlan"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

type delayedLinuxInspection struct {
	Backend
	ready chan struct{}
}

func (backend delayedLinuxInspection) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	select {
	case <-ctx.Done():
		return factorynative.DistributionState{}, ctx.Err()
	case <-backend.ready:
		return factorynative.DistributionState{SystemID: NewLinuxDestination, Empty: true}, nil
	}
}

func TestLinuxLANEnterDoesNotBlockStatusOrLeave(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	service := &Service{config: Config{
		Name:       "linux-entry",
		Interfaces: func() ([]lancontrol.Interface, error) { return []lancontrol.Interface{{IP: "127.0.0.1"}}, nil },
		Prefix:     func(string, netip.Addr) (netip.Prefix, error) { return netip.MustParsePrefix("127.0.0.0/8"), nil },
	}}
	defer service.Close()
	enter := lancontrol.Request{Verb: "enter", Role: "receiver", LinuxInstance: "new"}
	if _, err := service.Command(ctx, enter); err == nil {
		t.Fatal("missing Linux backend fell back to factory")
	}
	for _, complete := range []bool{false, true} {
		ready := make(chan struct{})
		service.config.LinuxBackend = func(id string) Backend {
			if id != "new" {
				t.Fatal(id)
			}
			return delayedLinuxInspection{ready: ready}
		}
		view, err := service.Command(ctx, enter)
		if err != nil || view.Phase != "inspecting" || view.LinuxInstance != "new" {
			t.Fatal(view, err)
		}
		if _, err := service.Command(ctx, lancontrol.Request{Verb: "accept", OfferID: "test"}); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
			t.Fatal(err)
		}
		if complete {
			close(ready)
		}
		for {
			view, err = service.Command(ctx, lancontrol.Request{Verb: "status"})
			if err != nil || ctx.Err() != nil {
				t.Fatal(view, err, ctx.Err())
			}
			if !complete || view.Phase == "ready" {
				break
			}
			time.Sleep(time.Millisecond)
		}
		view, err = service.Command(ctx, lancontrol.Request{Verb: "leave"})
		if err != nil || view.Role != "off" || view.LinuxInstance != "" {
			t.Fatal(view, err)
		}
	}
}

func seedLinuxLANPool(t *testing.T, poolDir, part, fsid, lineage string, fill byte) linuxstore.Row {
	t.Helper()
	if err := os.MkdirAll(poolDir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(poolDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	tree := t.TempDir()
	payload := bytes.Repeat([]byte{fill}, 3*distchunk.MinChunkSize+4096)
	for i := range payload {
		payload[i] ^= byte((i * 29) & 0xff)
	}
	if err := os.WriteFile(filepath.Join(tree, "rootfs.bin"), payload, 0644); err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(t.TempDir(), "root.tar")
	if err := linuxstore.PackTarRootTree(tree, tarPath); err != nil {
		t.Fatal(err)
	}
	rootRaw, err := os.ReadFile(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	k := []byte("KERNEL-" + strings.Repeat("k", 2048))
	i := []byte("INITRD-" + strings.Repeat("i", 2048))
	var buf bytes.Buffer
	info, err := linuxbundle.Pack(t.Context(), &buf, linuxbundle.Raw, linuxbundle.Release{
		SystemID:  "ubuntu-teaching",
		LineageID: lineage,
		Revision:  1,
	}, []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: int64(len(k)), Reader: bytes.NewReader(k)},
		{Slot: "V0", Kind: "initrd", Size: int64(len(i)), Reader: bytes.NewReader(i)},
		{Slot: "V0", Kind: "root.ext4", Size: int64(len(rootRaw)), Reader: bytes.NewReader(rootRaw)},
	})
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Import(t.Context(), root, part, fsid, "Ubuntu 教学系统", bytes.NewReader(buf.Bytes()), int64(buf.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func startModeNode(t *testing.T, ctx context.Context, name, role string, backend Backend, wrap func(distnet.Handlers) distnet.Handlers) *mode {
	t.Helper()
	st, err := backend.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := &mode{
		ctx:        ctx,
		prefix:     netip.MustParsePrefix("127.0.0.0/8"),
		local:      summarize(st),
		history:    st.Release,
		baseBytes:  st.V0Bytes,
		childBytes: st.V1Bytes,
		freeBytes:  st.FreeBytes,
		backend:    backend,
		cache:      t.TempDir(),
		peers:      map[string]*member{},
		view:       lancontrol.Snapshot{Role: role, Phase: "ready"},
	}
	handlers := m.handlers()
	if wrap != nil {
		handlers = wrap(handlers)
	}
	node, err := distnet.Start(distnet.Config{
		BindIP:   netip.MustParseAddr("127.0.0.1"),
		Name:     name,
		Handlers: handlers,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.node = node
	t.Cleanup(func() { _ = node.Close(); m.wg.Wait() })
	return m
}

func waitModePhase(t *testing.T, ctx context.Context, m *mode, want string) lancontrol.Snapshot {
	t.Helper()
	for {
		snap := m.snapshot()
		if snap.Phase == want {
			return snap
		}
		if snap.Phase == "failed" && want != "failed" {
			t.Fatalf("unexpected failure waiting for %s: %s", want, snap.Message)
		}
		if err := wait(ctx, 15*time.Millisecond); err != nil {
			t.Fatalf("timeout waiting for %s (last=%+v)", want, snap)
		}
	}
}

func registerPeerOnSender(t *testing.T, sender, recv *mode) string {
	t.Helper()
	p := recv.node.Peer()
	sender.mu.Lock()
	local, hist, bBytes, cBytes := sender.local, sender.history, sender.baseBytes, sender.childBytes
	sender.mu.Unlock()
	recv.mu.Lock()
	rBrief := recv.local
	rFree := recv.freeBytes
	recv.mu.Unlock()
	act, behind, sz := decision(rBrief, previewInfo{Target: local, BaseBytes: bBytes, ChildBytes: cBytes}, hist)
	sender.mu.Lock()
	sender.peers[p.Pin] = &member{
		endpoint: p,
		state:    rBrief,
		view:     lancontrol.Peer{ID: p.Pin, Fingerprint: p.Pin, Name: p.Name, IP: "127.0.0.1", Revision: rBrief.Revision, Action: act, Behind: behind, Total: sz, Free: rFree, Phase: "ready"},
	}
	sender.mu.Unlock()
	return p.Pin
}

func TestNewLinuxDestinationOnlyAcceptsLinux(t *testing.T) {
	for system, want := range map[string]string{"linux-ubuntu": "full", "linux-": "blocked", "win": "blocked", "linux-../bad": "blocked"} {
		action, _, _ := decision(brief{System: ":linux-new", Empty: true}, previewInfo{Target: brief{System: system, Base: "base"}}, nil)
		if action != want {
			t.Fatalf("%s: %s, want %s", system, action, want)
		}
	}
}

func TestLinuxLANDaisyChainP2PResumeReceiptBackfillAndForkReject(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	lineageA := strings.Repeat("a", 32)
	senderPool := t.TempDir()
	senderRow := seedLinuxLANPool(t, senderPool, "11111111-1111-4111-8111-111111111111", "11111111-1111-4111-8111-222222222222", lineageA, 0x41)
	senderBackend := &linuxlan.LinuxBackend{
		PoolDir:      senderPool,
		ScratchDir:   t.TempDir(),
		PoolPARTUUID: "11111111-1111-4111-8111-111111111111",
		FSUUID:       "11111111-1111-4111-8111-222222222222",
		SystemID:     "ubuntu-teaching",
		InstanceID:   senderRow.InstanceID,
	}
	recv1Pool := t.TempDir()
	recv1Backend := &linuxlan.LinuxBackend{
		PoolDir:      recv1Pool,
		ScratchDir:   t.TempDir(),
		PoolPARTUUID: "22222222-2222-4222-8222-111111111111",
		FSUUID:       "22222222-2222-4222-8222-222222222222",
		SystemID:     "ubuntu-teaching",
		DefaultName:  "Recv-1",
	}
	recv2Pool := t.TempDir()
	recv2Backend := &linuxlan.LinuxBackend{
		PoolDir:      recv2Pool,
		ScratchDir:   t.TempDir(),
		PoolPARTUUID: "33333333-3333-4333-8333-111111111111",
		FSUUID:       "33333333-3333-4333-8333-222222222222",
		SystemID:     "ubuntu-teaching",
		DefaultName:  "Recv-2",
	}

	var dropAfterOneBlock atomic.Bool
	var servedCount atomic.Int32
	sender := startModeNode(t, ctx, "linux-sender", "sender", senderBackend, func(h distnet.Handlers) distnet.Handlers {
		orig := h.Block
		h.Block = func(c context.Context, p distnet.Peer, s distnet.Session, digest string) ([]byte, error) {
			if dropAfterOneBlock.Load() && servedCount.Add(1) > 1 {
				return nil, context.Canceled
			}
			return orig(c, p, s, digest)
		}
		return h
	})
	recv1 := startModeNode(t, ctx, "linux-recv1", "receiver", recv1Backend, nil)
	recv2 := startModeNode(t, ctx, "linux-recv2", "receiver", recv2Backend, nil)

	p1 := registerPeerOnSender(t, sender, recv1)
	p2 := registerPeerOnSender(t, sender, recv2)

	// 1. Daisy-Chain ("chain") full V0 transfer across Sender -> Recv-1 -> Recv-2!
	if err := sender.send(lancontrol.Request{Peers: []string{p1, p2}, Topology: "chain"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*mode{recv1, recv2} {
		var invID string
		for invID == "" {
			if invs := r.node.Invitations(); len(invs) > 0 {
				invID = invs[len(invs)-1].ID
			} else if err := wait(ctx, 10*time.Millisecond); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.accept(invID); err != nil {
			t.Fatal(err)
		}
	}
	waitModePhase(t, ctx, recv1, "done")
	waitModePhase(t, ctx, recv2, "done")
	waitModePhase(t, ctx, sender, "done")

	// 2. Publish V1 (r2) on Sender, refresh sender state, and run P2P V1-only incremental with disconnect + resume!
	sRoot, _ := os.OpenRoot(senderPool)
	_, _ = linuxstore.BeginDraft(sRoot, senderRow.InstanceID)
	v1Payload := make([]byte, 2*distchunk.MaxChunkSize+256*1024)
	for i := range v1Payload {
		v1Payload[i] = byte((i*131 + i>>11) & 0xff)
	}
	if err := os.WriteFile(filepath.Join(senderPool, senderRow.InstanceID, "draft", "upper", "v1-data.bin"), v1Payload, 0644); err != nil {
		sRoot.Close()
		t.Fatal(err)
	}
	if _, err := linuxstore.PublishDraft(ctx, sRoot, senderPool, senderRow.InstanceID, linuxstore.TarRootMerger{}, 1<<30); err != nil {
		sRoot.Close()
		t.Fatal(err)
	}
	sRoot.Close()

	stSender, err := senderBackend.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sender.mu.Lock()
	sender.local = summarize(stSender)
	sender.history = stSender.Release
	sender.baseBytes, sender.childBytes = stSender.V0Bytes, stSender.V1Bytes
	sender.mu.Unlock()

	p1 = registerPeerOnSender(t, sender, recv1)
	if sender.peers[p1].view.Action != "v1-only" {
		t.Fatalf("expected v1-only incremental action, got %+v", sender.peers[p1].view)
	}

	// Disconnect after 1 block
	dropAfterOneBlock.Store(true)
	servedCount.Store(0)
	prevInvCount := len(recv1.node.Invitations())
	if err := sender.send(lancontrol.Request{Peers: []string{p1}, Topology: "p2p"}); err != nil {
		t.Fatal(err)
	}
	for len(recv1.node.Invitations()) <= prevInvCount {
		if err := wait(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	invs := recv1.node.Invitations()
	if err := recv1.accept(invs[len(invs)-1].ID); err != nil {
		t.Fatal(err)
	}
	waitModePhase(t, ctx, recv1, "failed")
	sender.mu.Lock()
	if sender.task != nil {
		sender.task.stop()
	}
	sender.mu.Unlock()
	<-sender.task.done

	// Resume without fault: ResumedBytes MUST be > 0 and V1 r2 completes!
	dropAfterOneBlock.Store(false)
	p1 = registerPeerOnSender(t, sender, recv1)
	prevInvCount = len(recv1.node.Invitations())
	if err := sender.send(lancontrol.Request{Peers: []string{p1}, Topology: "p2p"}); err != nil {
		t.Fatal(err)
	}
	for len(recv1.node.Invitations()) <= prevInvCount {
		if err := wait(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	invs = recv1.node.Invitations()
	if err := recv1.accept(invs[len(invs)-1].ID); err != nil {
		t.Fatal(err)
	}
	resumedSnap := waitModePhase(t, ctx, recv1, "done")
	waitModePhase(t, ctx, sender, "done")
	if resumedSnap.Resumed <= 0 {
		t.Fatalf("expected chunk-level resume bytes > 0, got %+v", resumedSnap)
	}

	// 3. Receipt backfill when already synced (0 bytes downloaded)!
	p1 = registerPeerOnSender(t, sender, recv1)
	if sender.peers[p1].view.Action != "up-to-date" {
		t.Fatalf("expected up-to-date action, got %+v", sender.peers[p1].view)
	}
	prevInvCount = len(recv1.node.Invitations())
	if err := sender.send(lancontrol.Request{Peers: []string{p1}, Topology: "p2p"}); err != nil {
		t.Fatal(err)
	}
	for len(recv1.node.Invitations()) <= prevInvCount {
		if err := wait(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	invs = recv1.node.Invitations()
	if err := recv1.accept(invs[len(invs)-1].ID); err != nil {
		t.Fatal(err)
	}
	backfillSnap := waitModePhase(t, ctx, recv1, "done")
	waitModePhase(t, ctx, sender, "done")
	if backfillSnap.Total != 0 {
		t.Fatalf("expected 0-byte receipt backfill, got total=%d", backfillSnap.Total)
	}

	// 4. Forked lineage peer rejection!
	forkPool := t.TempDir()
	forkRow := seedLinuxLANPool(t, forkPool, "44444444-4444-4444-8444-111111111111", "44444444-4444-4444-8444-222222222222", strings.Repeat("f", 32), 0x77)
	forkNode := startModeNode(t, ctx, "linux-fork", "receiver", &linuxlan.LinuxBackend{
		PoolDir:      forkPool,
		ScratchDir:   t.TempDir(),
		PoolPARTUUID: "44444444-4444-4444-8444-111111111111",
		FSUUID:       "44444444-4444-4444-8444-222222222222",
		SystemID:     "ubuntu-teaching",
		InstanceID:   forkRow.InstanceID,
	}, nil)
	pf := registerPeerOnSender(t, sender, forkNode)
	if sender.peers[pf].view.Action != "base-mismatch" && sender.peers[pf].view.Action != "conflict" {
		t.Fatalf("expected forked peer to be rejected, got %+v", sender.peers[pf].view)
	}
	if err := sender.send(lancontrol.Request{Peers: []string{pf}, Topology: "p2p"}); err == nil {
		t.Fatal("expected send to forked peer to fail")
	}
}

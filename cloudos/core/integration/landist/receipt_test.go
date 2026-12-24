package landist

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"clouddesktop/cloudos/core/internal/lanservice"
)

func TestCoordinatorRecoversLostCommitReceiptWithoutReinstall(t *testing.T) {
	if testing.Short() {
		t.Skip("local coordinator with disk fixtures")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	images := fixtureImages(t)
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	port := reserveFixturePort(t)
	backend := makeFixtureBackend(t, images[0])
	var attempts, blocks atomic.Int32
	firstReceipt, discard := make(chan struct{}), make(chan struct{})
	seed := faultCoordinator(t, nic, port, 11, makeFixtureBackend(t, images[4]), func(handlers distnet.Handlers) distnet.Handlers {
		receipt, block := handlers.Receipt, handlers.Block
		handlers.Receipt = func(ctx context.Context, peer distnet.Peer, session distnet.Session, payload []byte) error {
			attempt := attempts.Add(1)
			if attempt == 1 {
				close(firstReceipt)
				select {
				case <-discard:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if attempt <= 3 {
				return errors.New("fixture discarded authenticated receipt before coordinator delivery")
			}
			return receipt(ctx, peer, session, payload)
		}
		handlers.Block = func(ctx context.Context, peer distnet.Peer, session distnet.Session, hash string) ([]byte, error) {
			data, err := block(ctx, peer, session, hash)
			if err == nil {
				blocks.Add(1)
			}
			return data, err
		}
		return handlers
	})
	receiver := coordinator(t, nic, port, 12, backend)
	enterFaultPair(t, ctx, seed, receiver, nic)
	first := sendFaultOffer(t, ctx, seed, receiver)
	if first.Action != "full" {
		t.Fatalf("first offer: %+v", first)
	}
	select {
	case <-firstReceipt:
	case <-ctx.Done():
		t.Fatal("no authenticated receipt reached the drop point")
	}
	backend.mutex.Lock()
	commits, stages := backend.commits, backend.stageCalls
	backend.mutex.Unlock()
	if commits != 1 || stages != 1 {
		t.Fatalf("receipt was not generated after a single commit: commits=%d stages=%d", commits, stages)
	}
	state := wireCommand(t, ctx, seed, lancontrol.Request{Verb: "status"})
	for _, peer := range state.Peers {
		if peer.Phase == "done" || state.Phase == "done" {
			t.Fatalf("completion reported before receipt delivery: %+v", state)
		}
	}
	close(discard)
	waitCoordinator(t, ctx, receiver, func(state lancontrol.Snapshot) bool { return state.Phase == "failed" })
	waitCoordinator(t, ctx, seed, func(state lancontrol.Snapshot) bool { return state.Phase == "failed" })
	before := blocks.Load()
	if attempts.Load() != 3 || before == 0 {
		t.Fatalf("expected three failed receipt attempts and some payload, got %d receipts %d blocks", attempts.Load(), before)
	}
	second := sendFaultOffer(t, ctx, seed, receiver)
	if second.Action != "up-to-date" || second.Total != 0 || second.ID == first.ID {
		t.Fatalf("re-pair should offer only receipt recovery: %+v", second)
	}
	waitCoordinator(t, ctx, receiver, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
	completed := waitCoordinator(t, ctx, seed, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
	backend.mutex.Lock()
	commits, stages = backend.commits, backend.stageCalls
	backend.mutex.Unlock()
	if attempts.Load() != 4 || blocks.Load() != before || commits != 1 || stages != 1 || completed.Total != 0 {
		t.Fatalf("receipt recovery transferred or committed again: attempts=%d blocks=%d→%d commits=%d stages=%d total=%d",
			attempts.Load(), before, blocks.Load(), commits, stages, completed.Total)
	}
}

func TestCoordinatorRetriesWhenCommitReceiptResponseIsLost(t *testing.T) {
	if testing.Short() {
		t.Skip("local coordinator with disk fixtures")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	images := fixtureImages(t)
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	port := reserveFixturePort(t)
	backend := makeFixtureBackend(t, images[0])
	var accepted atomic.Int32
	seed := faultCoordinator(t, nic, port, 11, makeFixtureBackend(t, images[4]), func(handlers distnet.Handlers) distnet.Handlers {
		receipt := handlers.Receipt
		handlers.Receipt = func(ctx context.Context, peer distnet.Peer, session distnet.Session, payload []byte) error {
			if err := receipt(ctx, peer, session, payload); err != nil {
				return err
			}
			if accepted.Add(1) == 1 {
				panic(http.ErrAbortHandler)
			}
			return nil
		}
		return handlers
	})
	receiver := coordinator(t, nic, port, 12, backend)
	enterFaultPair(t, ctx, seed, receiver, nic)
	sendFaultOffer(t, ctx, seed, receiver)
	waitCoordinator(t, ctx, seed, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
	waitCoordinator(t, ctx, receiver, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
	backend.mutex.Lock()
	commits, stages := backend.commits, backend.stageCalls
	backend.mutex.Unlock()
	if accepted.Load() != 2 || commits != 1 || stages != 1 {
		t.Fatalf("lost response: receipt deliveries=%d commits=%d stages=%d", accepted.Load(), commits, stages)
	}
}

func TestCoordinatorResumesVerifiedChunksAfterReceiverRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("local coordinator with disk fixtures")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	images := fixtureImages(t)
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	port := reserveFixturePort(t)
	backend := makeFixtureBackend(t, images[0])
	var mu sync.Mutex
	verifiedOnFirstRun := make(map[string]bool)
	var requests, resumed, redundant atomic.Int32
	var secondRun atomic.Bool
	checkpoint := make(chan struct{})
	seed := faultCoordinator(t, nic, port, 11, makeFixtureBackend(t, images[4]), func(handlers distnet.Handlers) distnet.Handlers {
		block := handlers.Block
		handlers.Block = func(ctx context.Context, peer distnet.Peer, session distnet.Session, hash string) ([]byte, error) {
			if secondRun.Load() {
				resumed.Add(1)
				mu.Lock()
				if verifiedOnFirstRun[hash] {
					redundant.Add(1)
				}
				mu.Unlock()
				return block(ctx, peer, session, hash)
			}
			ordinal := requests.Add(1)
			if ordinal >= 2 {
				if ordinal == 2 {
					close(checkpoint)
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			data, err := block(ctx, peer, session, hash)
			if err == nil {
				mu.Lock()
				verifiedOnFirstRun[hash] = true
				mu.Unlock()
			}
			return data, err
		}
		return handlers
	})
	receiver := coordinator(t, nic, port, 12, backend)
	enterFaultPair(t, ctx, seed, receiver, nic)
	first := sendFaultOffer(t, ctx, seed, receiver)
	select {
	case <-checkpoint:
	case <-ctx.Done():
		t.Fatal("did not receive a block before the simulated interruption")
	}
	wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "cancel"})
	waitCoordinator(t, ctx, receiver, func(state lancontrol.Snapshot) bool { return state.Phase == "cancelled" })
	waitCoordinator(t, ctx, seed, func(state lancontrol.Snapshot) bool { return state.Phase == "failed" })
	backend.mutex.Lock()
	commits := backend.commits
	backend.mutex.Unlock()
	if commits != 0 {
		t.Fatal("interrupted staging committed an image")
	}
	receiver.Close()
	secondRun.Store(true)
	receiver = coordinator(t, nic, port, 12, backend)
	wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "enter", Role: "receiver", Interface: nic})
	second := sendFaultOffer(t, ctx, seed, receiver)
	if second.ID == first.ID || second.Action != "full" {
		t.Fatalf("expected a fresh invitation for the uncommitted target: %+v", second)
	}
	waitCoordinator(t, ctx, receiver, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
	waitCoordinator(t, ctx, seed, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
	backend.mutex.Lock()
	commits, stages := backend.commits, backend.stageCalls
	backend.mutex.Unlock()
	if commits != 1 || stages != 2 || resumed.Load() == 0 || redundant.Load() != 0 {
		t.Fatalf("resume: commits=%d stage calls=%d new downloads=%d refetched=%d", commits, stages, resumed.Load(), redundant.Load())
	}
}

func faultCoordinator(t *testing.T, nic string, port, ipv4 int, backend lanservice.Backend, wrap func(distnet.Handlers) distnet.Handlers) *lanservice.Service {
	t.Helper()
	ip := netip.MustParseAddr(fmt.Sprint(fixtureIPBase, ipv4))
	service := lanservice.New(lanservice.Config{Backend: backend, Port: port, Name: "landist-fault-seed",
		CacheDir: t.TempDir(), WrapHandlers: wrap,
		Interfaces: func() ([]lancontrol.Interface, error) {
			return []lancontrol.Interface{{Name: nic, IP: ip.String()}}, nil
		},
		Prefix: func(name string, candidate netip.Addr) (netip.Prefix, error) {
			if name != nic || candidate != ip {
				return netip.Prefix{}, errors.New("refusing non-fixture interface")
			}
			return netip.PrefixFrom(candidate, 8).Masked(), nil
		}})
	t.Cleanup(service.Close)
	return service
}

func enterFaultPair(t *testing.T, ctx context.Context, seed, receiver *lanservice.Service, nic string) {
	t.Helper()
	wireCommand(t, ctx, seed, lancontrol.Request{Verb: "enter", Role: "sender", Interface: nic})
	wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "enter", Role: "receiver", Interface: nic})
}

func sendFaultOffer(t *testing.T, ctx context.Context, seed, receiver *lanservice.Service) lancontrol.Offer {
	t.Helper()
	state := wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "status"})
	lookup := wireCommand(t, ctx, seed, lancontrol.Request{Verb: "lookup", IP: fixtureIPBase + "12"})
	for _, peer := range lookup.Peers {
		if peer.Fingerprint != state.Fingerprint {
			continue
		}
		wireCommand(t, ctx, seed, lancontrol.Request{Verb: "send", Peers: []string{peer.ID}, Topology: "p2p"})
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		monitor := time.NewTicker(time.Second)
		defer monitor.Stop()
		lastLog := time.Now()
		for {
			status := wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "status"})
			if len(status.Offers) == 1 {
				offer := status.Offers[0]
				wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "accept", OfferID: offer.ID})
				return offer
			}
			select {
			case <-ticker.C:
			case <-monitor.C:
				source := wireCommand(t, ctx, seed, lancontrol.Request{Verb: "status"})
				if source.Phase == "failed" {
					t.Fatalf("sender failed before invitation: %s; receiver: %s", source.Message, status.Phase)
				}
				if time.Since(lastLog) >= 30*time.Second {
					t.Logf("waiting for invitation: sender=%s %s; receiver=%s", source.Phase, source.Message, status.Phase)
					lastLog = time.Now()
				}
			case <-ctx.Done():
				t.Fatalf("missing re-pair invitation: %+v", status)
			}
		}
	}
	t.Fatalf("receiver fingerprint not selectable: %+v", lookup)
	return lancontrol.Offer{}
}

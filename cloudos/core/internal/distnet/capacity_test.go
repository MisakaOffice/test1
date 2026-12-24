package distnet_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distnet"
)

func TestCompletedInvitationsDoNotExhaustCapacity(t *testing.T) {
	seed := node(t, distnet.Config{Name: "seed"})
	receiver := node(t, distnet.Config{Name: "receiver"})
	for round := range 12 {
		session := distnet.Session{ID: fmt.Sprintf("resend-%d", round), ManifestSHA256: digest([]byte("target"))}
		invitation, err := seed.Invite(t.Context(), receiver.Peer(), session)
		if err != nil {
			t.Fatalf("round %d invite: %v", round, err)
		}
		if err := receiver.Respond(invitation.ID, round%2 == 0); err != nil {
			t.Fatal(err)
		}
		want := distnet.Accepted
		if round%2 != 0 {
			want = distnet.Rejected
		}
		if state, err := seed.PairingStatus(t.Context(), invitation); err != nil || state != want {
			t.Fatalf("pairing status %q, want %q: %v", state, want, err)
		}
		seed.Revoke(receiver.Peer(), session)
		receiver.Revoke(seed.Peer(), session)
		if _, err := seed.PairingStatus(t.Context(), invitation); !errors.Is(err, distnet.ErrUnauthorized) {
			t.Fatalf("revoked invitation: %v", err)
		}
		if len(seed.AcceptedPeers(session)) != 0 || len(receiver.Invitations()) != 0 {
			t.Fatal("completed session still selectable")
		}
	}
}

func Test128PeersConcurrentPairingReceiptsAndResend(t *testing.T) {
	if testing.Short() {
		t.Skip("128 real TLS peer certificates and listeners")
	}
	const count = 128
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var deliveries atomic.Int32
	var bulkActive, bulkPeak atomic.Int32
	content := []byte("validated chunk")
	contentHash := digest(content)
	seed := node(t, distnet.Config{Name: "seed", Handlers: distnet.Handlers{
		Block: func(ctx context.Context, _ distnet.Peer, _ distnet.Session, hash string) ([]byte, error) {
			if hash != contentHash {
				return nil, distnet.ErrNotFound
			}
			active := bulkActive.Add(1)
			defer bulkActive.Add(-1)
			for peak := bulkPeak.Load(); active > peak; peak = bulkPeak.Load() {
				if bulkPeak.CompareAndSwap(peak, active) {
					break
				}
			}
			select {
			case <-time.After(30 * time.Millisecond):
				return content, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		Receipt: func(_ context.Context, _ distnet.Peer, _ distnet.Session, receipt []byte) error {
			if string(receipt) != "committed" {
				return distnet.ErrIntegrity
			}
			select {
			case <-time.After(30 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
			deliveries.Add(1)
			return nil
		},
	}})
	nodes := make([]*distnet.Node, 0, count)
	peers := make([]distnet.Peer, 0, count)
	for index := range count {
		receiver := node(t, distnet.Config{Name: fmt.Sprintf("peer-%d", index)})
		nodes = append(nodes, receiver)
		peers = append(peers, receiver.Peer())
	}
	var previous distnet.Session
	for round := range 3 {
		session := distnet.Session{ID: fmt.Sprintf("capacity-%d", round), ManifestSHA256: digest([]byte("manifest"))}
		if round != 0 {
			if got := len(seed.AcceptedPeers(previous)); got != count {
				t.Fatalf("previous receipt window lost: %d grants", got)
			}
			for _, receiver := range nodes {
				seed.Revoke(receiver.Peer(), previous)
				receiver.Revoke(seed.Peer(), previous)
			}
			if err := nodes[0].SendReceipt(ctx, seed.Peer(), previous, []byte("committed")); !errors.Is(err, distnet.ErrUnauthorized) {
				t.Fatalf("old receipt remained authorized after new run began: %v", err)
			}
		}
		var group sync.WaitGroup
		for _, receiver := range nodes {
			group.Go(func() {
				invitation, err := seed.Invite(ctx, receiver.Peer(), session)
				if err != nil {
					t.Errorf("round %d invite %s: %v", round, receiver.Peer().Name, err)
					return
				}
				if err := receiver.Respond(invitation.ID, true); err != nil {
					t.Error(err)
					return
				}
				if state, err := seed.PairingStatus(ctx, invitation); err != nil || state != distnet.Accepted {
					t.Errorf("round %d status %s: %q, %v", round, receiver.Peer().Name, state, err)
				}
			})
		}
		group.Wait()
		if t.Failed() {
			return
		}
		if _, err := seed.SignRoster(session, peers); err != nil {
			t.Fatal(err)
		}
		for _, receiver := range nodes {
			if round == 0 {
				group.Go(func() {
					if data, err := receiver.FetchBlock(ctx, seed.Peer(), session, contentHash); err != nil || string(data) != string(content) {
						t.Errorf("round %d block %s: %q, %v", round, receiver.Peer().Name, data, err)
					}
				})
			}
			group.Go(func() {
				if err := receiver.SendReceipt(ctx, seed.Peer(), session, []byte("committed")); err != nil {
					t.Errorf("round %d receipt %s: %v", round, receiver.Peer().Name, err)
				}
			})
		}
		group.Wait()
		if t.Failed() {
			return
		}
		if got := deliveries.Load(); got != int32((round+1)*count) {
			t.Fatalf("round %d delivered %d receipts", round, got)
		}
		if peak := bulkPeak.Load(); peak < 2 || peak > 16 {
			t.Fatalf("bulk concurrency should allow multiple calls but not exceed 16, got %d", peak)
		}
		previous = session
	}
}

func TestOutboundQueueRespectsCallerDeadline(t *testing.T) {
	entered := make(chan struct{}, 9)
	release := make(chan struct{})
	seed := node(t, distnet.Config{Name: "busy", Handlers: distnet.Handlers{
		Block: func(ctx context.Context, _ distnet.Peer, _ distnet.Session, _ string) ([]byte, error) {
			entered <- struct{}{}
			select {
			case <-release:
				return []byte("block"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}})
	client := node(t, distnet.Config{Name: "client"})
	session := distnet.Session{ID: "outbound-limit", ManifestSHA256: digest([]byte("manifest"))}
	pair(t, seed, client, session)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var group sync.WaitGroup
	defer group.Wait()
	defer close(release)
	hash := digest([]byte("block"))
	for range 8 {
		group.Go(func() {
			if _, err := client.FetchBlock(ctx, seed.Peer(), session, hash); err != nil {
				t.Error(err)
			}
		})
	}
	for range 8 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	queued, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if _, err := client.FetchBlock(queued, seed.Peer(), session, hash); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ninth call: %v", err)
	}
	select {
	case <-entered:
		t.Fatal("queued request reached the seed")
	default:
	}
}

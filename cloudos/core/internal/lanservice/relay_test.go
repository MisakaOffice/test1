package lanservice

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
)

func TestRelayFetchUsesAcceptedRosterAndFallsBackToSeed(t *testing.T) {
	for _, topology := range []string{"chain", "p2p"} {
		t.Run(topology, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			block := []byte("verified by SHA-256")
			hash := distchunk.Sum(block)
			var seedHits, relayHits atomic.Int32
			seed := relayNode(t, "seed", func(context.Context, distnet.Peer, distnet.Session, string) ([]byte, error) {
				seedHits.Add(1)
				return block, nil
			})
			upstream := relayNode(t, "upstream", func(context.Context, distnet.Peer, distnet.Session, string) ([]byte, error) {
				relayHits.Add(1)
				return block, nil
			})
			leaf := relayNode(t, "leaf", nil)
			unaccepted := relayNode(t, "unaccepted", nil)
			doc := delivery{Topology: topology, Roster: []distnet.Peer{upstream.Peer(), leaf.Peer(), unaccepted.Peer()}}
			session := distnet.Session{ID: "relay-test", ManifestSHA256: distchunk.Sum(pack(doc)).String()}
			seedMode := &mode{node: seed}
			seedJob := &job{ctx: ctx, document: doc, session: session}
			seedMode.task = seedJob
			upstreamInvite := relayPair(t, ctx, seed, upstream, session)
			seedMode.publishRoster(seedJob)
			leafInvite := relayPair(t, ctx, seed, leaf, session)
			seedMode.publishRoster(seedJob)
			upstreamMode, leafMode := &mode{node: upstream}, &mode{node: leaf}
			upstreamJob, leafJob := &job{ctx: ctx, session: session}, &job{ctx: ctx, session: session}
			_, stopUpstream := upstreamMode.relayFetch(upstreamJob, doc, upstreamInvite)
			defer stopUpstream()
			fetch, stopLeaf := leafMode.relayFetch(leafJob, doc, leafInvite)
			defer stopLeaf()
			for relayHits.Load() == 0 {
				readRelay(t, ctx, fetch, hash, block)
				if err := wait(ctx, 50*time.Millisecond); err != nil {
					t.Fatal("mutual relay authorization not established")
				}
			}
			if _, err := leaf.FetchBlock(ctx, unaccepted.Peer(), session, hash.String()); !errors.Is(err, distnet.ErrUnauthorized) {
				t.Fatalf("unaccepted relay authorized: %v", err)
			}
			if err := upstream.Close(); err != nil {
				t.Fatal(err)
			}
			before := seedHits.Load()
			retriesBefore := leafJob.retries.Load()
			readRelay(t, ctx, fetch, hash, block)
			if seedHits.Load() != before+1 {
				t.Fatal("offline upstream did not fall back to the seed")
			}
			if leafJob.retries.Load() != retriesBefore+1 {
				t.Fatal("fallback was not counted as one retry")
			}
			canceled, stop := context.WithCancel(ctx)
			stop()
			if _, err := fetch(canceled, hash); !errors.Is(err, context.Canceled) {
				t.Fatalf("fetch ignored cancellation: %v", err)
			}
			if leafJob.retries.Load() != retriesBefore+1 {
				t.Fatal("canceled call incremented retries")
			}
			stopLeaf()
			if _, err := fetch(ctx, hash); !errors.Is(err, context.Canceled) {
				t.Fatalf("cleanup did not stop fetch: %v", err)
			}
			if _, err := leaf.FetchBlock(ctx, upstream.Peer(), session, hash.String()); !errors.Is(err, distnet.ErrUnauthorized) {
				t.Fatalf("relay grant survived cleanup: %v", err)
			}
		})
	}
}

func TestRelayEdgesPreserveChainAndP2POrder(t *testing.T) {
	first, middle, last := distnet.Peer{Name: "first"}, distnet.Peer{Name: "middle"}, distnet.Peer{Name: "last"}
	planned := []distnet.Peer{first, middle, last}
	selected, upstream := relayEdges("chain", planned, last)
	if len(selected) != 2 || len(upstream) != 2 || upstream[0] != middle || upstream[1] != first {
		t.Fatalf("chain edges: selected=%+v upstream=%+v", selected, upstream)
	}
	selected, upstream = relayEdges("chain", planned, first)
	if len(selected) != 2 || len(upstream) != 0 {
		t.Fatalf("chain first node: selected=%+v upstream=%+v", selected, upstream)
	}
	selected, upstream = relayEdges("p2p", planned, middle)
	if len(selected) != 2 || len(upstream) != 2 || upstream[0] != first || upstream[1] != last {
		t.Fatalf("P2P edges: selected=%+v upstream=%+v", selected, upstream)
	}
	if !rosterSubset(planned, []distnet.Peer{first, last}) || rosterSubset(planned, []distnet.Peer{last, first}) {
		t.Fatal("accepted roster must preserve the selected chain ordering")
	}
}

func TestChainWaitsForPredecessorAndReprobesMissingBlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	block := []byte("late predecessor content")
	hash := distchunk.Sum(block)
	var seedHits, relayHits atomic.Int32
	seed := relayNode(t, "seed", func(context.Context, distnet.Peer, distnet.Session, string) ([]byte, error) {
		seedHits.Add(1)
		return block, nil
	})
	relay := relayNode(t, "predecessor", func(context.Context, distnet.Peer, distnet.Session, string) ([]byte, error) {
		if relayHits.Add(1) == 1 {
			return nil, distnet.ErrNotFound
		}
		return block, nil
	})
	leaf := relayNode(t, "leaf", nil)
	session := distnet.Session{ID: "chain-join", ManifestSHA256: hash.String()}
	doc := delivery{Topology: "chain", Roster: []distnet.Peer{relay.Peer(), leaf.Peer()}}
	leafInvite := relayPair(t, ctx, seed, leaf, session)
	seedJob := &job{ctx: ctx, document: doc, session: session}
	seedMode := &mode{node: seed, task: seedJob}
	seedMode.publishRoster(seedJob)
	leafJob := &job{ctx: ctx}
	fetch, cleanup := (&mode{node: leaf}).relayFetch(leafJob, doc, leafInvite)
	defer cleanup()
	result := make(chan error, 1)
	go func() {
		reader, err := fetch(ctx, hash)
		if err == nil {
			_ = reader.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("leaf fetched before predecessor joined: %v", err)
	case <-time.After(225 * time.Millisecond):
	}
	relayPair(t, ctx, seed, relay, session)
	seedMode.publishRoster(seedJob)
	roster, err := relay.FetchRoster(ctx, seed.Peer(), session)
	if err != nil {
		t.Fatal(err)
	}
	if err := relay.AuthorizeRoster(seed.Peer(), session, roster, []distnet.Peer{leaf.Peer()}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if seedHits.Load() != 0 || relayHits.Load() != 2 || leafJob.retries.Load() != 1 {
		t.Fatalf("seed=%d relay=%d retries=%d", seedHits.Load(), relayHits.Load(), leafJob.retries.Load())
	}
}

func relayNode(t *testing.T, name string, handler func(context.Context, distnet.Peer, distnet.Session, string) ([]byte, error)) *distnet.Node {
	t.Helper()
	node, err := distnet.Start(distnet.Config{
		BindIP: netip.MustParseAddr("127.0.0.1"), Name: name,
		Handlers: distnet.Handlers{Block: handler},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Close() })
	return node
}

func relayPair(t *testing.T, ctx context.Context, seed, receiver *distnet.Node, session distnet.Session) distnet.Invitation {
	t.Helper()
	invitation, err := seed.Invite(ctx, receiver.Peer(), session)
	if err != nil {
		t.Fatal(err)
	}
	incoming := receiver.Invitations()
	if len(incoming) != 1 || incoming[0].ID != invitation.ID {
		t.Fatalf("invitation not delivered: %+v", incoming)
	}
	if err := receiver.Respond(invitation.ID, true); err != nil {
		t.Fatal(err)
	}
	if state, err := seed.PairingStatus(ctx, invitation); err != nil || state != distnet.Accepted {
		t.Fatalf("pair: %v, %v", state, err)
	}
	return incoming[0]
}

func readRelay(t *testing.T, ctx context.Context, fetch distchunk.FetchFunc, hash distchunk.Hash, want []byte) {
	t.Helper()
	reader, err := fetch(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if data, err := io.ReadAll(reader); err != nil || string(data) != string(want) {
		t.Fatalf("block: %q, %v", data, err)
	}
}

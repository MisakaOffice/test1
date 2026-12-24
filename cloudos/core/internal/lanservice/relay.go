package lanservice

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
)

const (
	rosterTimeout   = time.Second
	rosterInterval  = 500 * time.Millisecond
	chainJoinBudget = 1200 * time.Millisecond
	relayBudget     = 1500 * time.Millisecond
	relayTimeout    = 500 * time.Millisecond
	relayCooldown   = 2 * time.Second
	reprobeDelay    = 180 * time.Millisecond
	seedTimeout     = 8 * time.Second
	seedRetryDelay  = 200 * time.Millisecond
)

// publishRoster is called outside m.mu after an invitation is confirmed.
// Holding m.mu serializes snapshots when several invitations finish together.
func (m *mode) publishRoster(j *job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.task != j || j.ctx.Err() != nil {
		return
	}
	accepted := make(map[string]distnet.Peer)
	for _, peer := range m.node.AcceptedPeers(j.session) {
		accepted[peer.Pin] = peer
	}
	var ordered []distnet.Peer
	for _, peer := range j.document.Roster {
		if accepted[peer.Pin] == peer {
			ordered = append(ordered, peer)
		}
	}
	if len(ordered) != 0 {
		_, _ = m.node.SignRoster(j.session, ordered)
	}
}

// relayFetch only grants edges in both the immutable delivery document and
// the accepted roster from the pinned seed. Each endpoint makes its own grant.
func (m *mode) relayFetch(j *job, doc delivery, in distnet.Invitation) (distchunk.FetchFunc, func()) {
	life, cancel := context.WithCancel(j.ctx)
	self := m.node.Peer()
	ready := make(chan struct{})
	markReady := sync.OnceFunc(func() { close(ready) })
	var preferred distnet.Peer
	if doc.Topology == "chain" {
		_, planned := relayEdges(doc.Topology, doc.Roster, self)
		if len(planned) != 0 {
			preferred = planned[0]
		}
	}
	joinUntil := time.Now().Add(chainJoinBudget)
	if preferred.Pin == "" {
		markReady()
	}
	var mu sync.Mutex
	var active sync.WaitGroup
	var once sync.Once
	var turn atomic.Uint64
	var stopped bool
	var authorized, upstream []distnet.Peer
	cooldown := make(map[string]time.Time)
	reprobeAfter := make(map[string]time.Time)
	active.Go(func() {
		defer markReady()
		for {
			notify, stop := context.WithTimeout(life, rosterTimeout)
			roster, err := m.node.FetchRoster(notify, in.Peer, in.Session)
			stop()
			if err == nil && life.Err() == nil {
				peers, err := distnet.VerifyRoster(roster, in.Session, in.Peer.Pin)
				if err == nil && rosterSubset(doc.Roster, peers) {
					selected, sources := relayEdges(doc.Topology, peers, self)
					if err := m.node.AuthorizeRoster(in.Peer, in.Session, roster, selected); err == nil {
						mu.Lock()
						for _, previous := range authorized {
							if !containsPeer(selected, previous) {
								m.node.Revoke(previous, in.Session)
							}
						}
						authorized, upstream = selected, sources
						mu.Unlock()
						if containsPeer(sources, preferred) {
							markReady()
						}
					}
				}
			}
			interval := rosterInterval
			select {
			case <-ready:
			default:
				interval = 150 * time.Millisecond
				if !time.Now().Before(joinUntil) {
					markReady()
				}
			}
			if wait(life, interval) != nil {
				return
			}
		}
	})
	fetch := func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		mu.Lock()
		if stopped {
			mu.Unlock()
			return nil, context.Canceled
		}
		active.Add(1)
		mu.Unlock()
		defer active.Done()
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		detach := context.AfterFunc(life, stop)
		defer detach()
		if life.Err() != nil {
			return nil, life.Err()
		}
		joinTimer := time.NewTimer(max(0, time.Until(joinUntil)))
		defer joinTimer.Stop()
		select {
		case <-ready:
		case <-joinTimer.C:
			markReady()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		mu.Lock()
		now := time.Now()
		sources := make([]distnet.Peer, 0, len(upstream))
		for _, peer := range upstream {
			if !now.Before(cooldown[peer.Pin]) {
				sources = append(sources, peer)
			}
		}
		mu.Unlock()
		var offset int
		if doc.Topology == "p2p" && len(sources) > 1 {
			offset = int((turn.Add(1) - 1) % uint64(len(sources)))
		}
		digest := hash.String()
		relayCtx, stopRelays := context.WithTimeout(ctx, relayBudget)
		defer stopRelays()
		failed := false
		for index := range sources {
			if relayCtx.Err() != nil {
				break
			}
			if failed {
				j.retries.Add(1)
			}
			peer := sources[(index+offset)%len(sources)]
			block, err := fetchRelayBlock(relayCtx, m.node, peer, in.Session, digest, relayTimeout)
			if doc.Topology == "chain" && (errors.Is(err, distnet.ErrNotFound) || errors.Is(err, distnet.ErrUnauthorized)) {
				mu.Lock()
				now := time.Now()
				reprobe := relayCtx.Err() == nil && !now.Before(reprobeAfter[peer.Pin])
				if reprobe {
					reprobeAfter[peer.Pin] = now.Add(relayCooldown)
				}
				mu.Unlock()
				if reprobe && wait(relayCtx, reprobeDelay) == nil {
					j.retries.Add(1)
					block, err = fetchRelayBlock(relayCtx, m.node, peer, in.Session, digest, relayTimeout)
				}
			}
			if err == nil {
				return io.NopCloser(bytes.NewReader(block)), nil
			}
			failed = true
			if ctx.Err() == nil && !errors.Is(err, distnet.ErrNotFound) && !errors.Is(err, distnet.ErrUnauthorized) {
				mu.Lock()
				cooldown[peer.Pin] = time.Now().Add(relayCooldown)
				mu.Unlock()
			}
		}
		stopRelays()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if failed {
			j.retries.Add(1)
		}
		block, err := fetchRelayBlock(ctx, m.node, in.Peer, in.Session, digest, seedTimeout)
		if err != nil && ctx.Err() == nil && !errors.Is(err, distnet.ErrUnauthorized) && !errors.Is(err, distnet.ErrIntegrity) && !errors.Is(err, distnet.ErrNotFound) {
			if err := wait(ctx, seedRetryDelay); err != nil {
				return nil, err
			}
			j.retries.Add(1)
			block, err = fetchRelayBlock(ctx, m.node, in.Peer, in.Session, digest, seedTimeout)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(block)), nil
	}
	cleanup := func() {
		once.Do(func() {
			mu.Lock()
			stopped = true
			cancel()
			mu.Unlock()
			active.Wait()
			for _, peer := range authorized {
				m.node.Revoke(peer, in.Session)
			}
		})
	}
	return fetch, cleanup
}

func fetchRelayBlock(ctx context.Context, node *distnet.Node, peer distnet.Peer, session distnet.Session, digest string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return node.FetchBlock(ctx, peer, session, digest)
}

func relayEdges(topology string, peers []distnet.Peer, self distnet.Peer) (selected, upstream []distnet.Peer) {
	var preceding []distnet.Peer
	found := false
	for _, peer := range peers {
		if peer == self {
			found = true
			continue
		}
		selected = append(selected, peer)
		if !found {
			preceding = append(preceding, peer)
		}
	}
	if !found {
		return nil, nil
	}
	if topology == "p2p" {
		return selected, selected
	}
	for index := len(preceding) - 1; index >= 0; index-- {
		upstream = append(upstream, preceding[index])
	}
	return selected, upstream
}

func rosterSubset(planned, accepted []distnet.Peer) bool {
	index := 0
	for _, peer := range planned {
		if index < len(accepted) && peer == accepted[index] {
			index++
		}
	}
	return index == len(accepted)
}

func containsPeer(peers []distnet.Peer, peer distnet.Peer) bool {
	for _, candidate := range peers {
		if candidate == peer {
			return true
		}
	}
	return false
}

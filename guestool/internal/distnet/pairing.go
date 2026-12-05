package distnet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/netip"
	"sort"
	"time"
)

const (
	invitationLifetime = 12 * time.Minute
	retiredLifetime    = 2 * time.Minute
)

type pairingRecord struct {
	Invitation
	expires time.Time
}

// Invite requests explicit receiver consent for a particular selected peer.
// It does not grant access until PairingStatus observes acceptance.
func (node *Node) Invite(ctx context.Context, peer Peer, session Session) (Invitation, error) {
	if !node.validPeer(peer) || !validSession(session) {
		return Invitation{}, fmt.Errorf("distnet: invalid peer or session")
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Invitation{}, err
	}
	invitation := Invitation{ID: hex.EncodeToString(nonce[:]), Peer: peer, Session: session, State: Pending}
	node.mu.Lock()
	if err := ctx.Err(); err != nil {
		node.mu.Unlock()
		return Invitation{}, err
	}
	now := time.Now()
	node.prunePairings(now)
	for _, previous := range node.outgoing {
		if previous.Peer == peer && previous.Session == session {
			invitation = previous.Invitation
			break
		}
	}
	if _, found := node.outgoing[invitation.ID]; !found {
		if len(node.outgoing) >= maxEntries {
			node.mu.Unlock()
			return Invitation{}, ErrBusy
		}
		node.outgoing[invitation.ID] = pairingRecord{Invitation: invitation, expires: now.Add(invitationLifetime)}
	}
	node.mu.Unlock()
	if invitation.State != Pending {
		return invitation, nil
	}
	var state PairingState
	request := wireRequest{Session: session, InvitationID: invitation.ID, Peer: node.self}
	err := node.jsonCall(ctx, peer, "/invite", request, &state)
	if err != nil {
		return invitation, err
	}
	if !validPairingState(state) {
		return invitation, ErrIntegrity
	}
	return invitation, nil
}

// Invitations returns pending requests, not authorizations.
func (node *Node) Invitations() []Invitation {
	node.mu.Lock()
	defer node.mu.Unlock()
	node.prunePairings(time.Now())
	result := make([]Invitation, 0, len(node.incoming))
	for _, invitation := range node.incoming {
		if invitation.State == Pending {
			result = append(result, invitation.Invitation)
		}
	}
	sort.Slice(result, func(left, right int) bool { return result[left].ID < result[right].ID })
	return result
}

// Respond records a local decision. There is no remote endpoint for it.
func (node *Node) Respond(id string, accept bool) error {
	node.mu.Lock()
	defer node.mu.Unlock()
	if err := node.ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	node.prunePairings(now)
	invitation, exists := node.incoming[id]
	if !exists {
		if _, retired := node.retired[id]; retired && !accept {
			return nil
		}
		return ErrNotFound
	}
	state := Rejected
	if accept {
		state = Accepted
	}
	if invitation.State == state {
		return nil
	}
	if invitation.State != Pending {
		return ErrUnauthorized
	}
	if accept {
		if err := node.grantLocked(invitation.Peer, invitation.Session); err != nil {
			return err
		}
	} else {
		node.retireIncoming(invitation, now)
		return nil
	}
	invitation.State = state
	invitation.expires = time.Time{}
	node.incoming[id] = invitation
	return nil
}

// PairingStatus refreshes only a locally issued invitation. Receiving an
// authenticated acceptance authorizes the selected peer for its exact session.
func (node *Node) PairingStatus(ctx context.Context, invitation Invitation) (PairingState, error) {
	node.mu.Lock()
	node.prunePairings(time.Now())
	stored, exists := node.outgoing[invitation.ID]
	node.mu.Unlock()
	if !exists || stored.Peer != invitation.Peer || stored.Session != invitation.Session {
		return "", ErrUnauthorized
	}
	if stored.State != Pending {
		return stored.State, nil
	}
	var state PairingState
	request := wireRequest{Session: stored.Session, InvitationID: stored.ID}
	if err := node.jsonCall(ctx, stored.Peer, "/pairing", request, &state); err != nil {
		return "", err
	}
	if !validPairingState(state) {
		return "", ErrIntegrity
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	node.prunePairings(time.Now())
	current, exists := node.outgoing[stored.ID]
	if !exists || current.Peer != stored.Peer || current.Session != stored.Session {
		return "", ErrUnauthorized
	}
	if current.State != Pending {
		return current.State, nil
	}
	if state == Accepted {
		if err := node.grantLocked(current.Peer, current.Session); err != nil {
			return "", err
		}
	}
	current.State = state
	if state == Accepted {
		current.expires = time.Time{}
	} else if state == Rejected {
		current.expires = time.Now().Add(retiredLifetime)
	}
	node.outgoing[current.ID] = current
	return state, nil
}

func validPairingState(state PairingState) bool {
	return state == Pending || state == Accepted || state == Rejected
}

// AcceptedPeers returns the currently granted peers that accepted local
// invitations for this session. It does not include manually added grants.
func (node *Node) AcceptedPeers(session Session) []Peer {
	node.mu.Lock()
	defer node.mu.Unlock()
	var result []Peer
	for pin, peer := range acceptedPeers(node.outgoing, session) {
		if node.grants[grantKey{pin, session}] == peer {
			result = append(result, peer)
		}
	}
	sort.Slice(result, func(left, right int) bool { return result[left].Pin < result[right].Pin })
	return result
}

// Authorize installs a local grant from trusted coordinator state. It does not
// imply user consent or communicate consent to any other node.
func (node *Node) Authorize(peer Peer, session Session) error {
	if !node.validPeer(peer) || !validSession(session) {
		return fmt.Errorf("distnet: invalid peer or session")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	return node.grantLocked(peer, session)
}

func (node *Node) grantLocked(peer Peer, session Session) error {
	if err := node.ctx.Err(); err != nil {
		return err
	}
	key := grantKey{peer.Pin, session}
	if previous, exists := node.grants[key]; exists {
		if previous != peer {
			return ErrUnauthorized
		}
		return nil
	}
	if len(node.grants) >= maxEntries {
		return ErrBusy
	}
	node.grants[key] = peer
	return nil
}

// Revoke removes a local grant and invalidates related invitation IDs.
func (node *Node) Revoke(peer Peer, session Session) {
	node.mu.Lock()
	defer node.mu.Unlock()
	delete(node.grants, grantKey{peer.Pin, session})
	if roster, exists := node.rosters[session]; exists && roster.members[peer.Pin].Pin != "" {
		delete(node.rosters, session)
	}
	now := time.Now()
	node.prunePairings(now)
	for id, invitation := range node.outgoing {
		if invitation.Peer.Pin == peer.Pin && invitation.Session == session {
			delete(node.outgoing, id)
		}
	}
	for _, invitation := range node.incoming {
		if invitation.Peer.Pin == peer.Pin && invitation.Session == session {
			node.retireIncoming(invitation, now)
		}
	}
}

func (node *Node) retireIncoming(record pairingRecord, now time.Time) {
	delete(node.incoming, record.ID)
	if len(node.retired) >= maxEntries {
		var oldest pairingRecord
		for _, previous := range node.retired {
			if oldest.ID == "" || previous.expires.Before(oldest.expires) {
				oldest = previous
			}
		}
		delete(node.retired, oldest.ID)
	}
	record.State = Rejected
	record.expires = now.Add(retiredLifetime)
	node.retired[record.ID] = record
}

func (node *Node) prunePairings(now time.Time) {
	for _, records := range []map[string]pairingRecord{node.incoming, node.outgoing, node.retired} {
		for id, record := range records {
			if !record.expires.IsZero() && !now.Before(record.expires) {
				delete(records, id)
			}
		}
	}
}

func (node *Node) granted(pin string, session Session, source netip.Addr) (Peer, bool) {
	node.mu.Lock()
	defer node.mu.Unlock()
	peer, exists := node.grants[grantKey{pin, session}]
	addr, err := netip.ParseAddrPort(peer.Address)
	return peer, exists && err == nil && addr.Addr() == source
}

func (node *Node) receiveInvitation(request wireRequest, pin string, source netip.Addr) (PairingState, error) {
	peer := request.Peer
	addr, err := netip.ParseAddrPort(peer.Address)
	if err != nil || addr.Addr() != source || peer.Pin != pin || !node.validPeer(peer) {
		return "", ErrUnauthorized
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	now := time.Now()
	node.prunePairings(now)
	if existing, exists := node.incoming[request.InvitationID]; exists {
		if existing.Peer != peer || existing.Session != request.Session {
			return "", ErrUnauthorized
		}
		return existing.State, nil
	}
	if retired, exists := node.retired[request.InvitationID]; exists {
		if retired.Peer != peer || retired.Session != request.Session {
			return "", ErrUnauthorized
		}
		return Rejected, nil
	}
	count := 0
	for _, invitation := range node.incoming {
		if invitation.Peer.Pin == pin || invitation.Peer.Address == peer.Address {
			count++
		}
	}
	if len(node.incoming) >= maxEntries || count >= 8 {
		return "", ErrBusy
	}
	node.incoming[request.InvitationID] = pairingRecord{
		Invitation: Invitation{ID: request.InvitationID, Peer: peer, Session: request.Session, State: Pending},
		expires:    now.Add(invitationLifetime),
	}
	return Pending, nil
}

func (node *Node) receivePairingStatus(request wireRequest, pin string, source netip.Addr) (PairingState, error) {
	node.mu.Lock()
	defer node.mu.Unlock()
	node.prunePairings(time.Now())
	invitation, exists := node.incoming[request.InvitationID]
	if !exists {
		invitation, exists = node.retired[request.InvitationID]
	}
	addr, err := netip.ParseAddrPort(invitation.Peer.Address)
	if !exists || err != nil || addr.Addr() != source || invitation.Peer.Pin != pin || invitation.Session != request.Session {
		return "", ErrUnauthorized
	}
	return invitation.State, nil
}

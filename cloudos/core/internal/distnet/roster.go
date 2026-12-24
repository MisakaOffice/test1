package distnet

import (
	"context"
	"encoding/json"
	"net/http"
)

const maxRosterBytes = 256 << 10

type rosterPayload struct {
	Session Session `json:"session"`
	Peers   []Peer  `json:"peers"`
}

type publishedRoster struct {
	signed  SignedRoster
	members map[string]Peer
}

// SignRoster publishes a signed ordering of explicitly invited peers that
// have accepted this exact session. Input order is preserved for chain mode.
func (node *Node) SignRoster(session Session, peers []Peer) (SignedRoster, error) {
	if !validSession(session) || len(peers) == 0 || len(peers) > maxEntries {
		return SignedRoster{}, ErrIntegrity
	}
	members := make(map[string]Peer, len(peers))
	node.mu.Lock()
	defer node.mu.Unlock()
	accepted := acceptedPeers(node.outgoing, session)
	for _, peer := range peers {
		if _, exists := members[peer.Pin]; exists {
			return SignedRoster{}, ErrIntegrity
		}
		if !node.validPeer(peer) || accepted[peer.Pin] != peer || node.grants[grantKey{peer.Pin, session}] != peer {
			return SignedRoster{}, ErrUnauthorized
		}
		members[peer.Pin] = peer
	}
	data, err := json.Marshal(rosterPayload{Session: session, Peers: peers})
	if err != nil {
		return SignedRoster{}, err
	}
	signed, err := node.sign(data, rosterDomain, maxRosterBytes)
	if err != nil {
		return SignedRoster{}, err
	}
	node.rosters[session] = publishedRoster{signed: SignedRoster(signed), members: members}
	return SignedRoster{
		Bytes: append([]byte(nil), signed.Bytes...), PublicKey: append([]byte(nil), signed.PublicKey...),
		Signature: append([]byte(nil), signed.Signature...),
	}, nil
}

func acceptedPeers(invitations map[string]pairingRecord, session Session) map[string]Peer {
	peers := make(map[string]Peer)
	for _, invitation := range invitations {
		if invitation.State == Accepted && invitation.Session == session {
			peers[invitation.Peer.Pin] = invitation.Peer
		}
	}
	return peers
}

func (node *Node) serveRoster(writer http.ResponseWriter, peer Peer, session Session) {
	node.mu.Lock()
	roster, exists := node.rosters[session]
	node.mu.Unlock()
	if !exists {
		writeError(writer, ErrNotFound)
		return
	}
	if roster.members[peer.Pin] != peer {
		writeError(writer, ErrUnauthorized)
		return
	}
	writeBytes(writer, roster.signed.PublicKey, roster.signed.Signature, roster.signed.Bytes)
}

// VerifyRoster checks the seed signature and returns the ordered roster.
func VerifyRoster(roster SignedRoster, session Session, originPin string) ([]Peer, error) {
	if !validSession(session) || !validDigest(originPin) || len(roster.Bytes) > maxRosterBytes ||
		verifySigned(SignedManifest(roster), rosterDomain, originPin) != nil {
		return nil, ErrIntegrity
	}
	var payload rosterPayload
	if json.Unmarshal(roster.Bytes, &payload) != nil || payload.Session != session || len(payload.Peers) == 0 || len(payload.Peers) > maxEntries {
		return nil, ErrIntegrity
	}
	seen := make(map[string]struct{}, len(payload.Peers))
	for _, peer := range payload.Peers {
		_, exists := seen[peer.Pin]
		if _, err := parsePeerAddr(peer); err != nil || exists || peer.Pin == originPin {
			return nil, ErrIntegrity
		}
		seen[peer.Pin] = struct{}{}
	}
	return payload.Peers, nil
}

// FetchRoster downloads the roster from the pinned seed without granting any
// access to listed peers.
func (node *Node) FetchRoster(ctx context.Context, seed Peer, session Session) (SignedRoster, error) {
	var roster SignedRoster
	err := node.contentCall(ctx, seed, "/roster", wireRequest{Session: session}, func(response *http.Response) error {
		signed, err := readSigned(response, maxRosterBytes)
		if err != nil {
			return err
		}
		roster = SignedRoster(signed)
		_, err = VerifyRoster(roster, session, seed.Pin)
		return err
	})
	if err != nil {
		return SignedRoster{}, err
	}
	return roster, nil
}

// AuthorizeRoster installs grants only for the locally selected subset. It
// requires a previously accepted inbound invitation from the roster's seed.
func (node *Node) AuthorizeRoster(seed Peer, session Session, roster SignedRoster, selected []Peer) error {
	peers, err := VerifyRoster(roster, session, seed.Pin)
	if err != nil {
		return err
	}
	members := make(map[string]Peer, len(peers))
	for _, peer := range peers {
		members[peer.Pin] = peer
	}
	if members[node.self.Pin] != node.self || len(selected) > len(peers)-1 {
		return ErrUnauthorized
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if err := node.ctx.Err(); err != nil {
		return err
	}
	if acceptedPeers(node.incoming, session)[seed.Pin] != seed || node.grants[grantKey{seed.Pin, session}] != seed {
		return ErrUnauthorized
	}
	add := make(map[grantKey]Peer, len(selected))
	for _, peer := range selected {
		if !node.validPeer(peer) || members[peer.Pin] != peer {
			return ErrUnauthorized
		}
		key := grantKey{peer.Pin, session}
		if existing, exists := node.grants[key]; exists {
			if existing != peer {
				return ErrUnauthorized
			}
			continue
		}
		add[key] = peer
	}
	if len(node.grants)+len(add) > maxEntries {
		return ErrBusy
	}
	for key, peer := range add {
		node.grants[key] = peer
	}
	return nil
}

package distnet

import (
	"context"
	"errors"
	"net/netip"
	"time"
)

// DefaultPort is the TCP port for manually entered peers. Discovery uses UDP.
const DefaultPort = 45836

const (
	MaxManifestBytes = 64 << 20
	MaxBlockBytes    = 16 << 20
	MaxEventBytes    = 64 << 10
	MaxPreviewBytes  = 4 << 10
	MaxSummaryBytes  = 4 << 10
)

var (
	ErrUnauthorized = errors.New("distnet: peer not authorized")
	ErrNotFound     = errors.New("distnet: content not available")
	ErrIntegrity    = errors.New("distnet: integrity check failed")
	ErrBusy         = errors.New("distnet: capacity exhausted")
)

// Config explicitly enables a node on one local IPv4 address. Port zero uses
// an ephemeral port. Advertise enables discovery responses (receiver mode).
type Config struct {
	BindIP    netip.Addr
	Interface string
	Port      int
	Name      string
	Advertise bool
	Timeout   time.Duration
	Handlers  Handlers
	Summary   func() []byte
}

// Peer is an endpoint and the lowercase SHA-256 fingerprint of its TLS public
// key (SPKI). Discovery results are untrusted until independently confirmed.
type Peer struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Pin     string `json:"pin"`
}

// Session scopes a peer authorization to one task and one opaque manifest.
type Session struct {
	ID             string `json:"id"`
	ManifestSHA256 string `json:"manifestSha256"`
	Preview        string `json:"preview,omitempty"`
}

type PairingState string

const (
	Pending  PairingState = "pending"
	Accepted PairingState = "accepted"
	Rejected PairingState = "rejected"
)

// Invitation is authenticated to Peer.Pin by TLS; the operator is responsible
// for confirming the fingerprint and session before approving it.
type Invitation struct {
	ID      string       `json:"id"`
	Peer    Peer         `json:"peer"`
	Session Session      `json:"session"`
	State   PairingState `json:"state"`
}

// SignedManifest can be relayed unchanged. It is verified against an expected
// origin pin, independently of the TLS pin of the peer serving it.
type SignedManifest struct {
	Bytes     []byte `json:"bytes"`
	PublicKey []byte `json:"publicKey"`
	Signature []byte `json:"signature"`
}

// SignedRoster carries an ordered list of selected peers, scoped to a session
// and signed by its seed. It is distinct from a signed manifest.
type SignedRoster SignedManifest

// Progress and receipts are opaque coordinator-defined bytes. A receipt must
// only be sent after local commit; transport does not interpret these bytes.
type Handlers struct {
	Manifest func(context.Context, Peer, Session) (SignedManifest, error)
	Block    func(context.Context, Peer, Session, string) ([]byte, error)
	Progress func(context.Context, Peer, Session, []byte) error
	Receipt  func(context.Context, Peer, Session, []byte) error
}

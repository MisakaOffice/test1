# LAN distribution transport

Coordinator API (`clouddesktop/cloudos/core/internal/distnet`):

```go
func Start(Config) (*Node, error)
func VerifyManifest(manifest SignedManifest, session Session, originPin string) error

func (node *Node) Peer() Peer
func (node *Node) Close() error
func (node *Node) Discover(ctx context.Context) ([]Peer, error)
func (node *Node) DiscoveryError() error
func (node *Node) Probe(ctx context.Context, address string) (Peer, []byte, error)
func (node *Node) Invite(ctx context.Context, peer Peer, session Session) (Invitation, error)
func (node *Node) Invitations() []Invitation
func (node *Node) Respond(id string, accept bool) error
func (node *Node) PairingStatus(ctx context.Context, invitation Invitation) (PairingState, error)
func (node *Node) AcceptedPeers(session Session) []Peer
func (node *Node) Authorize(peer Peer, session Session) error
func (node *Node) Revoke(peer Peer, session Session)
func (node *Node) SignManifest(payload []byte) (SignedManifest, error)
func (node *Node) FetchManifest(ctx context.Context, peer Peer, session Session, originPin string) (SignedManifest, error)
func (node *Node) FetchBlock(ctx context.Context, peer Peer, session Session, digest string) ([]byte, error)
func (node *Node) SendProgress(ctx context.Context, peer Peer, session Session, payload []byte) error
func (node *Node) SendReceipt(ctx context.Context, peer Peer, session Session, payload []byte) error
func (node *Node) SignRoster(session Session, peers []Peer) (SignedRoster, error)
func (node *Node) FetchRoster(ctx context.Context, seed Peer, session Session) (SignedRoster, error)
func (node *Node) AuthorizeRoster(seed Peer, session Session, roster SignedRoster, selected []Peer) error
func VerifyRoster(roster SignedRoster, session Session, originPin string) ([]Peer, error)
```

Start only in an explicit sender or receiver flow. `Config.Advertise` enables
replies to link-local IPv4 discovery queries. `Config.Port` zero uses an
ephemeral TCP port. For manual entry use the displayed `Peer.Address` and
independently compare the full `Peer.Pin`; discovery is not proof of identity.
If joining multicast fails, `Start` leaves the TLS endpoint available for
manual entry; check `DiscoveryError` to explain why advertising is unavailable.
`Probe` requests public status via HTTPS and checks that the claimed pin is
the key used by TLS. It does not establish trust or accept a pairing. Pass a
literal IPv4 address (default TCP port) or `IPv4:port`. Compare against a known
pin before use. `Config.Summary` must return only sanitized public status (up
to 4 KiB); the optional immutable `Session.Preview` is JSON (up to 4 KiB).

The seed signs the exact manifest bytes. Build `Session` with an application
task ID and the lowercase hex SHA-256 of those bytes. Invite only selected
peers. The receiver reads `Invitations`, confirms the inviter's fingerprint and
session, and calls `Respond`. The sender polls `PairingStatus` until accepted.
This establishes a mutual, session-scoped grant. Activate local install only
after the receiver's own confirmation and application safety checks.

The seed and relays use the same handlers. A relay returns only blocks it can
serve, or `ErrNotFound`; it can also return the original `SignedManifest`.
`FetchManifest` verifies the original signer's independently established pin,
even when fetching via another peer. For P2P, try selected upstreams; for a
chain, try the predecessor, then earlier approved upstreams or the seed.
`Authorize` explicitly installs a local grant for a selected relay edge from
trusted coordinator state, not from discovery; install it on both endpoints.
Alternatively, the seed supplies an ordered roster with `SignRoster`, which
publishes only peers whose invitations the seed has confirmed as accepted.
Receivers fetch it directly from the pinned seed and call `VerifyRoster` to
inspect the ordered list. `AuthorizeRoster` requires the receiver's accepted
invitation from that seed, its membership in the roster, and an explicitly
selected subset. No relay authorization is installed by downloading a roster.
The coordinator owns membership and upstream ordering, persistence, retry,
install, receipt semantics, and replay-safe receipt handling.

Revoke each selected peer when its task ends, after the last outbound event;
revocation releases the grant and active invitation capacity. Abandoned pending
invitations expire after 12 minutes. Rejected inbound IDs are independently capped
and retained briefly so polling can observe rejection. Per-node limits are eight
outbound calls, 128 control handlers, and 16 concurrent manifest/block handlers;
all requests and queue waits are time-bounded.

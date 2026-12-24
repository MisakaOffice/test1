package distnet_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distnet"
)

var loopback = netip.MustParseAddr("127.0.0.1")

func node(t *testing.T, cfg distnet.Config) *distnet.Node {
	t.Helper()
	cfg.BindIP = loopback
	created, err := distnet.Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = created.Close() })
	return created
}

func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func pair(t *testing.T, seed, receiver *distnet.Node, session distnet.Session) {
	t.Helper()
	ctx := t.Context()
	invitation, err := seed.Invite(ctx, receiver.Peer(), session)
	if err != nil || invitation.State != distnet.Pending {
		t.Fatalf("invite: %+v, %v", invitation, err)
	}
	incoming := receiver.Invitations()
	if len(incoming) != 1 || incoming[0].Peer != seed.Peer() || incoming[0].ID != invitation.ID || incoming[0].Session != session {
		t.Fatalf("incoming invitations: %+v", incoming)
	}
	if err := receiver.Respond(invitation.ID, true); err != nil {
		t.Fatal(err)
	}
	if state, err := seed.PairingStatus(ctx, invitation); err != nil || state != distnet.Accepted {
		t.Fatalf("accept: %q, %v", state, err)
	}
}

func TestPairingGrantsAndAuthenticatedEvents(t *testing.T) {
	ctx := t.Context()
	manifestBytes := []byte{0x00, 0x01, 0xff}
	session := distnet.Session{ID: "release-3", ManifestSHA256: digest(manifestBytes)}
	var progress, receipts atomic.Int32
	receiver := node(t, distnet.Config{Name: "receiver"})
	outsider := node(t, distnet.Config{Name: "outsider"})
	observe := func(counter *atomic.Int32) func(context.Context, distnet.Peer, distnet.Session, []byte) error {
		return func(_ context.Context, peer distnet.Peer, actual distnet.Session, data []byte) error {
			if peer != receiver.Peer() || actual != session || !bytes.Equal(data, manifestBytes) {
				return distnet.ErrIntegrity
			}
			counter.Add(1)
			return nil
		}
	}
	var signed distnet.SignedManifest
	seed := node(t, distnet.Config{Name: "seed", Handlers: distnet.Handlers{
		Manifest: func(context.Context, distnet.Peer, distnet.Session) (distnet.SignedManifest, error) {
			return signed, nil
		},
		Progress: observe(&progress),
		Receipt:  observe(&receipts),
	}})
	var err error
	signed, err = seed.SignManifest(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	wrongPin := receiver.Peer()
	wrongPin.Pin = outsider.Peer().Pin
	if _, err := seed.Invite(ctx, wrongPin, session); !errors.Is(err, distnet.ErrIntegrity) {
		t.Fatalf("unpinned endpoint: %v", err)
	}
	if err := outsider.Authorize(seed.Peer(), session); err != nil {
		t.Fatal(err)
	}
	if err := outsider.SendReceipt(ctx, seed.Peer(), session, manifestBytes); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("unselected receipt: %v", err)
	}
	declined, err := seed.Invite(ctx, outsider.Peer(), session)
	if err != nil {
		t.Fatal(err)
	}
	if err := outsider.Respond(declined.ID, false); err != nil {
		t.Fatal(err)
	}
	if state, err := seed.PairingStatus(ctx, declined); state != distnet.Rejected || err != nil {
		t.Fatalf("reject: %q, %v", state, err)
	}
	if err := outsider.SendReceipt(ctx, seed.Peer(), session, manifestBytes); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("rejected receipt: %v", err)
	}
	if _, err := receiver.FetchManifest(ctx, seed.Peer(), session, seed.Peer().Pin); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("manifest without acceptance: %v", err)
	}
	pair(t, seed, receiver, session)
	manifest, err := receiver.FetchManifest(ctx, seed.Peer(), session, seed.Peer().Pin)
	if err != nil || !bytes.Equal(manifest.Bytes, manifestBytes) {
		t.Fatalf("opaque manifest: %+v, %v", manifest, err)
	}
	otherSession := session
	otherSession.ID = "unselected-task"
	if err := receiver.SendProgress(ctx, seed.Peer(), otherSession, manifestBytes); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("cross-session progress: %v", err)
	}
	otherSession = session
	otherSession.Preview = `{"revision":4}`
	if err := receiver.SendProgress(ctx, seed.Peer(), otherSession, manifestBytes); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("changed preview: %v", err)
	}
	if err := receiver.SendProgress(ctx, seed.Peer(), session, manifestBytes); err != nil {
		t.Fatal(err)
	}
	if progress.Load() != 1 || receipts.Load() != 0 {
		t.Fatal("progress was treated as a receipt")
	}
	if err := receiver.SendReceipt(ctx, seed.Peer(), session, manifestBytes); err != nil || receipts.Load() != 1 {
		t.Fatalf("receipt not delivered: %v", err)
	}
	seed.Revoke(receiver.Peer(), session)
	if err := receiver.SendReceipt(ctx, seed.Peer(), session, manifestBytes); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("receipt after revocation: %v", err)
	}
}

func TestProbeDoesNotPairAndPreviewIsImmutable(t *testing.T) {
	ctx := t.Context()
	summary := []byte(`{"sealed":true}`)
	seed := node(t, distnet.Config{Name: "seed"})
	receiver := node(t, distnet.Config{Name: "receiver", Summary: func() []byte { return summary }})
	peer, public, err := seed.Probe(ctx, receiver.Peer().Address)
	if err != nil || peer != receiver.Peer() || !bytes.Equal(public, summary) {
		t.Fatalf("probe: %+v %q %v", peer, public, err)
	}
	session := distnet.Session{ID: "preview", ManifestSHA256: digest(summary), Preview: `{"revision":3}`}
	if _, err := seed.FetchManifest(ctx, peer, session, peer.Pin); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("probe granted content access: %v", err)
	}
	invalid := session
	invalid.Preview = `not JSON`
	if _, err := seed.Invite(ctx, peer, invalid); err == nil {
		t.Fatal("invalid preview accepted")
	}
	invalid.Preview = `"` + string(bytes.Repeat([]byte{'a'}, distnet.MaxPreviewBytes)) + `"`
	if _, err := seed.Invite(ctx, peer, invalid); err == nil {
		t.Fatal("oversized preview accepted")
	}
	for _, addr := range []string{"localhost:45836", "192.0.2.1:45836", "127.0.0.1:0", "127.0.0.1:00080"} {
		if _, _, err := seed.Probe(ctx, addr); err == nil {
			t.Fatalf("invalid probe address accepted: %s", addr)
		}
	}
	pair(t, seed, receiver, session)
}

func TestSeedAndRelayUseSameContentProtocol(t *testing.T) {
	ctx := t.Context()
	manifestBytes := []byte("release manifest")
	session := distnet.Session{ID: "release-3", ManifestSHA256: digest(manifestBytes)}
	first := []byte("first verified block")
	second := []byte("second verified block")
	var signed distnet.SignedManifest
	manifestHandler := func(context.Context, distnet.Peer, distnet.Session) (distnet.SignedManifest, error) {
		return signed, nil
	}
	seed := node(t, distnet.Config{Handlers: distnet.Handlers{
		Manifest: manifestHandler,
		Block: func(_ context.Context, _ distnet.Peer, _ distnet.Session, id string) ([]byte, error) {
			switch id {
			case digest(first):
				return first, nil
			case digest(second):
				return second, nil
			default:
				return nil, distnet.ErrNotFound
			}
		},
	}})
	var err error
	signed, err = seed.SignManifest(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	var cached atomic.Bool
	var relayed []byte
	relay := node(t, distnet.Config{Handlers: distnet.Handlers{
		Manifest: manifestHandler,
		Block: func(_ context.Context, _ distnet.Peer, _ distnet.Session, id string) ([]byte, error) {
			if id == digest(second) {
				return []byte("invalid payload"), nil
			}
			if cached.Load() && id == digest(first) {
				return relayed, nil
			}
			return nil, distnet.ErrNotFound
		},
	}})
	leaf := node(t, distnet.Config{})
	pair(t, seed, relay, session)
	pair(t, seed, leaf, session)
	outsider := node(t, distnet.Config{})
	if _, err := seed.SignRoster(session, []distnet.Peer{relay.Peer(), leaf.Peer(), outsider.Peer()}); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("unselected roster entry: %v", err)
	}
	if _, err := seed.SignRoster(session, []distnet.Peer{relay.Peer(), leaf.Peer()}); err != nil {
		t.Fatal(err)
	}
	roster, err := leaf.FetchRoster(ctx, seed.Peer(), session)
	if err != nil {
		t.Fatal(err)
	}
	peers, err := distnet.VerifyRoster(roster, session, seed.Peer().Pin)
	if err != nil || len(peers) != 2 || peers[0] != relay.Peer() || peers[1] != leaf.Peer() {
		t.Fatalf("ordered roster: %+v, %v", peers, err)
	}
	if _, err := leaf.FetchBlock(ctx, relay.Peer(), session, digest(first)); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("roster auto-authorized relay: %v", err)
	}
	if err := outsider.Authorize(seed.Peer(), session); err != nil {
		t.Fatal(err)
	}
	if err := outsider.AuthorizeRoster(seed.Peer(), session, roster, []distnet.Peer{relay.Peer()}); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("nonmember used roster: %v", err)
	}
	if err := leaf.AuthorizeRoster(seed.Peer(), session, roster, []distnet.Peer{outsider.Peer()}); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("accepted out-of-roster relay: %v", err)
	}
	changed := session
	changed.Preview = `{"revision":3}`
	if _, err := distnet.VerifyRoster(roster, changed, seed.Peer().Pin); !errors.Is(err, distnet.ErrIntegrity) {
		t.Fatalf("roster detached from preview: %v", err)
	}
	for _, edge := range [][2]*distnet.Node{{relay, leaf}, {leaf, relay}} {
		if err := edge[0].AuthorizeRoster(seed.Peer(), session, roster, []distnet.Peer{edge[1].Peer()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := leaf.FetchBlock(ctx, relay.Peer(), session, digest(first)); !errors.Is(err, distnet.ErrNotFound) {
		t.Fatalf("uncached block: %v", err)
	}
	relayed, err = relay.FetchBlock(ctx, seed.Peer(), session, digest(first))
	if err != nil {
		t.Fatal(err)
	}
	cached.Store(true)
	if _, err := leaf.FetchManifest(ctx, relay.Peer(), session, relay.Peer().Pin); !errors.Is(err, distnet.ErrIntegrity) {
		t.Fatalf("relay substituted origin: %v", err)
	}
	if _, err := leaf.FetchManifest(ctx, relay.Peer(), session, seed.Peer().Pin); err != nil {
		t.Fatal(err)
	}
	if got, err := leaf.FetchBlock(ctx, relay.Peer(), session, digest(first)); err != nil || !bytes.Equal(got, first) {
		t.Fatalf("relayed block %q: %v", got, err)
	}
	if _, err := leaf.FetchBlock(ctx, relay.Peer(), session, digest(second)); !errors.Is(err, distnet.ErrIntegrity) {
		t.Fatalf("corrupt block: %v", err)
	}
	if err := relay.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.FetchBlock(ctx, relay.Peer(), session, digest(second)); err == nil {
		t.Fatal("offline relay did not fail")
	}
	if got, err := leaf.FetchBlock(ctx, seed.Peer(), session, digest(second)); err != nil || !bytes.Equal(got, second) {
		t.Fatalf("seed fallback block %q: %v", got, err)
	}
}

func TestManifestLimitAndTampering(t *testing.T) {
	if testing.Short() {
		t.Skip("large manifest boundary test")
	}
	data := make([]byte, distnet.MaxManifestBytes+1)
	var signed distnet.SignedManifest
	seed := node(t, distnet.Config{Handlers: distnet.Handlers{
		Manifest: func(context.Context, distnet.Peer, distnet.Session) (distnet.SignedManifest, error) {
			return signed, nil
		},
	}})
	if _, err := seed.SignManifest(data); err == nil {
		t.Fatal("oversized manifest accepted")
	}
	data = data[:distnet.MaxManifestBytes]
	data[len(data)-1] = 0xff
	session := distnet.Session{ID: "manifest-limit", ManifestSHA256: digest(data)}
	var err error
	signed, err = seed.SignManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	receiver := node(t, distnet.Config{})
	pair(t, seed, receiver, session)
	got, err := receiver.FetchManifest(t.Context(), seed.Peer(), session, seed.Peer().Pin)
	if err != nil || len(got.Bytes) != len(data) || got.Bytes[len(got.Bytes)-1] != 0xff {
		t.Fatalf("fetch maximum-size manifest: %d, %v", len(got.Bytes), err)
	}
	got.Signature[0] ^= 1
	if err := distnet.VerifyManifest(got, session, seed.Peer().Pin); !errors.Is(err, distnet.ErrIntegrity) {
		t.Fatalf("mutated signature verified: %v", err)
	}
}

func TestReceiptLimitWithMaximumPreview(t *testing.T) {
	payload := bytes.Repeat([]byte{0xa5}, distnet.MaxEventBytes)
	session := distnet.Session{
		ID: "maximum-receipt", ManifestSHA256: digest([]byte("synthetic manifest")),
		Preview: `"` + string(bytes.Repeat([]byte{'<'}, distnet.MaxPreviewBytes-2)) + `"`,
	}
	receiver := node(t, distnet.Config{})
	var receipts atomic.Int32
	seed := node(t, distnet.Config{Handlers: distnet.Handlers{
		Receipt: func(_ context.Context, peer distnet.Peer, actual distnet.Session, raw []byte) error {
			if peer != receiver.Peer() || actual != session || !bytes.Equal(raw, payload) {
				return distnet.ErrIntegrity
			}
			receipts.Add(1)
			return nil
		},
	}})
	pair(t, seed, receiver, session)
	if err := receiver.SendReceipt(t.Context(), seed.Peer(), session, payload); err != nil {
		t.Fatalf("maximum receipt with maximum preview: %v", err)
	}
	if err := receiver.SendReceipt(t.Context(), seed.Peer(), session, append(bytes.Clone(payload), 0)); err == nil {
		t.Fatal("maximum receipt plus one byte accepted")
	}
	wrongSession := session
	wrongSession.ManifestSHA256 = digest([]byte("other manifest"))
	if err := receiver.SendReceipt(t.Context(), seed.Peer(), wrongSession, payload); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("receipt for a different manifest was not denied: %v", err)
	}
	if receipts.Load() != 1 {
		t.Fatalf("wrong number of accepted receipts: %d", receipts.Load())
	}
}

func TestDiscoveryOnlyOptedInReceivers(t *testing.T) {
	sender := node(t, distnet.Config{Name: "sender"})
	receiver := node(t, distnet.Config{Name: "receiver", Advertise: true})
	quiet := node(t, distnet.Config{Name: "quiet"})
	peers, err := sender.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(peers, receiver.Peer()) || slices.Contains(peers, quiet.Peer()) || slices.Contains(peers, sender.Peer()) {
		t.Fatalf("discovered %+v, want only %+v", peers, receiver.Peer())
	}
}

func TestBindUnlistedLoopbackAlias(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	alias := netip.MustParseAddr("127.0.0.12")
	for _, iface := range interfaces {
		if iface.Flags&(net.FlagUp|net.FlagLoopback) != net.FlagUp|net.FlagLoopback {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err != nil || prefix.Addr() != loopback || !prefix.Contains(alias) {
				continue
			}
			listener, err := net.Listen("tcp4", netip.AddrPortFrom(alias, 0).String())
			if err != nil {
				t.Skipf("OS cannot bind loopback alias %s: %v", alias, err)
			}
			_ = listener.Close()
			seed := node(t, distnet.Config{})
			receiver, err := distnet.Start(distnet.Config{BindIP: alias, Interface: iface.Name, Name: "alias", Advertise: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = receiver.Close() })
			peers, err := seed.Discover(t.Context())
			if err != nil || !slices.Contains(peers, receiver.Peer()) {
				t.Fatalf("discover alias: %+v, %v", peers, err)
			}
			peer, _, err := seed.Probe(t.Context(), receiver.Peer().Address)
			if err != nil || peer != receiver.Peer() {
				t.Fatalf("probe alias: %+v, %v", peer, err)
			}
			pair(t, seed, receiver, distnet.Session{ID: "alias", ManifestSHA256: digest([]byte("alias"))})
			return
		}
	}
	t.Skip("no up loopback with IPv4 alias in its address prefix")
}

func TestBoundedCall(t *testing.T) {
	var entered atomic.Bool
	server := node(t, distnet.Config{Handlers: distnet.Handlers{
		Block: func(ctx context.Context, _ distnet.Peer, _ distnet.Session, _ string) ([]byte, error) {
			entered.Store(true)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}})
	client := node(t, distnet.Config{Timeout: 250 * time.Millisecond})
	session := distnet.Session{ID: "bounded", ManifestSHA256: digest([]byte("manifest"))}
	pair(t, server, client, session)
	start := time.Now()
	if _, err := client.FetchBlock(t.Context(), server.Peer(), session, digest([]byte("block"))); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline: %v", err)
	}
	if !entered.Load() || time.Since(start) > 2*time.Second {
		t.Fatal("handler not reached or deadline not enforced")
	}
}

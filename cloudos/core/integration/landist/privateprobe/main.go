package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"sync/atomic"
	"time"

	"clouddesktop/cloudos/core/internal/distnet"
)

const prefix = "CLOUDOS_PRIVATE_LAN:"

var fixture = []byte("CloudOS disposable private LAN transport fixture\n")

type probe struct {
	role, nonce string
	bind        netip.Addr
	peerIP      netip.Addr
	iface       string
	node        *distnet.Node
	started     time.Time
}

func main() {
	if len(os.Args) != 4 || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(os.Args[2]) {
		os.Exit(2)
	}
	run := probe{role: os.Args[1], nonce: os.Args[2], iface: os.Args[3], started: time.Now()}
	if err := run.execute(); err != nil {
		run.event("error", map[string]any{"error": err.Error()})
		os.Exit(1)
	}
}

func (run *probe) execute() error {
	switch run.role {
	case "sender":
		run.bind, run.peerIP = netip.MustParseAddr("198.18.42.11"), netip.MustParseAddr("198.18.42.12")
	case "receiver":
		run.bind, run.peerIP = netip.MustParseAddr("198.18.42.12"), netip.MustParseAddr("198.18.42.11")
	default:
		return fmt.Errorf("unexpected probe role")
	}
	iface, err := net.InterfaceByName(run.iface)
	if err != nil || iface.Flags&net.FlagLoopback != 0 {
		return fmt.Errorf("no nonloopback fixture interface: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	hash := sha256.Sum256(fixture)
	digest := hex.EncodeToString(hash[:])
	session := distnet.Session{ID: run.nonce, ManifestSHA256: digest, Preview: `{"probe":true}`}
	var manifest atomic.Pointer[distnet.SignedManifest]
	var actualPeer atomic.Pointer[distnet.Peer]
	gotReceipt := make(chan struct{}, 1)
	cfg := distnet.Config{BindIP: run.bind, Interface: iface.Name, Port: distnet.DefaultPort, Name: run.role, Timeout: 3 * time.Second}
	if run.role == "receiver" {
		cfg.Advertise = true
		cfg.Summary = func() []byte { return []byte(`{"diskless":true}`) }
	} else {
		cfg.Handlers = distnet.Handlers{
			Manifest: func(context.Context, distnet.Peer, distnet.Session) (distnet.SignedManifest, error) {
				if signed := manifest.Load(); signed != nil {
					return *signed, nil
				}
				return distnet.SignedManifest{}, distnet.ErrNotFound
			},
			Block: func(_ context.Context, _ distnet.Peer, _ distnet.Session, requested string) ([]byte, error) {
				if requested != digest {
					return nil, distnet.ErrNotFound
				}
				return fixture, nil
			},
			Receipt: func(_ context.Context, peer distnet.Peer, got distnet.Session, receipt []byte) error {
				if selected := actualPeer.Load(); selected == nil || peer != *selected || got != session || string(receipt) != digest {
					return distnet.ErrIntegrity
				}
				run.event("receipt", map[string]any{"peer": peer, "sha256": digest})
				select {
				case gotReceipt <- struct{}{}:
				default:
				}
				return nil
			},
		}
	}
	run.node, err = distnet.Start(cfg)
	if err != nil {
		return err
	}
	defer run.node.Close()
	if err := run.node.DiscoveryError(); err != nil {
		return err
	}
	run.event("ready", map[string]any{"peer": run.node.Peer(), "interface": run.iface, "mac": iface.HardwareAddr.String()})
	if run.role == "receiver" {
		return run.receive(ctx, session, digest)
	}
	signed, err := run.node.SignManifest(fixture)
	if err != nil {
		return err
	}
	manifest.Store(&signed)
	peer, err := run.discover(ctx)
	if err != nil {
		return err
	}
	actualPeer.Store(&peer)
	invitation, err := run.node.Invite(ctx, peer, session)
	if err != nil {
		return err
	}
	for {
		state, err := run.node.PairingStatus(ctx, invitation)
		if err != nil || state == distnet.Rejected {
			return fmt.Errorf("pairing: %q %v", state, err)
		}
		if state == distnet.Accepted {
			break
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
	run.event("accepted", map[string]any{"peer": peer, "invitation": invitation.ID})
	select {
	case <-gotReceipt:
		return pause(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (run *probe) discover(ctx context.Context) (distnet.Peer, error) {
	address := netip.AddrPortFrom(run.peerIP, distnet.DefaultPort).String()
	for range 5 {
		peers, err := run.node.Discover(ctx)
		if err != nil {
			return distnet.Peer{}, err
		}
		for _, peer := range peers {
			if peer.Address != address || peer.Name != "receiver" {
				continue
			}
			run.event("discovered", map[string]any{"peer": peer, "responseCount": len(peers)})
			verified, summary, err := run.node.Probe(ctx, address)
			if err != nil || peer != verified || string(summary) != `{"diskless":true}` {
				return distnet.Peer{}, fmt.Errorf("probe did not match discovery pin or status: %v", err)
			}
			run.event("probed", map[string]any{"peer": verified, "summary": json.RawMessage(summary)})
			return verified, nil
		}
	}
	return distnet.Peer{}, fmt.Errorf("expected fixture receiver did not answer multicast")
}

func (run *probe) receive(ctx context.Context, session distnet.Session, digest string) error {
	address := netip.AddrPortFrom(run.peerIP, distnet.DefaultPort).String()
	for {
		for _, invitation := range run.node.Invitations() {
			if invitation.Session != session || invitation.Peer.Address != address || invitation.Peer.Name != "sender" {
				continue
			}
			peer, _, err := run.node.Probe(ctx, address)
			if err != nil || peer != invitation.Peer {
				return fmt.Errorf("invite TLS pin did not match sender probe: %v", err)
			}
			if err := run.node.Respond(invitation.ID, true); err != nil {
				return err
			}
			run.event("responded", map[string]any{"peer": peer, "invitation": invitation.ID})
			for range 20 {
				manifest, err := run.node.FetchManifest(ctx, peer, session, peer.Pin)
				if err == nil && bytes.Equal(manifest.Bytes, fixture) {
					data, err := run.node.FetchBlock(ctx, peer, session, digest)
					if err != nil || !bytes.Equal(data, fixture) {
						return fmt.Errorf("verified block mismatch: %v", err)
					}
					if err := run.node.SendReceipt(ctx, peer, session, []byte(digest)); err != nil {
						return err
					}
					run.event("verified", map[string]any{"bytes": len(data), "sha256": digest})
					return nil
				}
				if err := pause(ctx); err != nil {
					return err
				}
			}
			return fmt.Errorf("accepted seed did not serve signed fixture")
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
}

func (run *probe) event(name string, fields map[string]any) {
	fields["nonce"], fields["role"], fields["event"] = run.nonce, run.role, name
	fields["ms"] = time.Since(run.started).Milliseconds()
	data, _ := json.Marshal(fields)
	fmt.Println(prefix + string(data))
}

func pause(ctx context.Context) error {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

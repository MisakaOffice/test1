package distnet

import (
	"errors"
	"net"
	"net/netip"
	"testing"
)

func TestMulticastJoinFailureAllowsManualPairing(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	blocked := errors.New("multicast prohibited")
	var attempts int
	receiver, err := start(Config{BindIP: loopback, Name: "receiver", Advertise: true}, func(ip netip.Addr) (*net.UDPConn, error) {
		attempts++
		if ip != loopback {
			t.Fatalf("joined nonselected interface: %s", ip)
		}
		return nil, blocked
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receiver.Close() })
	if attempts != 1 || !errors.Is(receiver.DiscoveryError(), blocked) || receiver.group != nil {
		t.Fatalf("advertise fallback: attempts=%d error=%v", attempts, receiver.DiscoveryError())
	}
	seed, err := Start(Config{BindIP: loopback, Name: "seed"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = seed.Close() })
	peer, _, err := seed.Probe(t.Context(), receiver.Peer().Address)
	if err != nil || peer != receiver.Peer() {
		t.Fatalf("manual probe: %+v, %v", peer, err)
	}
	session := Session{ID: "manual", ManifestSHA256: sha([]byte("manifest"))}
	invitation, err := seed.Invite(t.Context(), peer, session)
	if err != nil {
		t.Fatal(err)
	}
	if err := receiver.Respond(invitation.ID, true); err != nil {
		t.Fatal(err)
	}
	if state, err := seed.PairingStatus(t.Context(), invitation); err != nil || state != Accepted {
		t.Fatalf("manual pairing: %q, %v", state, err)
	}
}

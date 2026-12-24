package autojoin

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"
)

var testPrefix = netip.MustParsePrefix("192.168.10.7/24")
var testPeer = netip.MustParseAddrPort("192.168.10.8:56789")

func TestDiscoveryAnonymousScopedAndCorrelated(t *testing.T) {
	query := newQuery()
	if bytes.Equal(query, newQuery()) || len(query) != len(magic)+16+32 || !bytes.Equal(query[len(magic)+16:], make([]byte, 32)) {
		t.Fatal("expected nonce and anonymous padding")
	}
	pin := strings.Repeat("ab", 32)
	answer := respond(query, testPeer, testPrefix, pin)
	if len(answer) != len(query) {
		t.Fatal("missing or amplified response")
	}
	if got := parseReply(query, answer, testPeer, testPrefix); got != pin {
		t.Fatal("incorrect pin", got)
	}
	if parseReply(newQuery(), answer, testPeer, testPrefix) != "" || parseReply(query, query, testPeer, testPrefix) != "" || respond(answer, testPeer, testPrefix, pin) != nil {
		t.Fatal("replay or reflection accepted")
	}
	for _, source := range []string{"192.168.10.7:1234", "192.168.10.8:0", "192.168.10.0:9000", "192.168.10.255:9000", "192.168.11.8:56789", "10.0.0.2:56789", "8.8.8.8:2345", "[::1]:9000"} {
		peer := netip.MustParseAddrPort(source)
		if respond(query, peer, testPrefix, pin) != nil || parseReply(query, answer, peer, testPrefix) != "" {
			t.Error("accepted", source)
		}
	}
	for _, packet := range [][]byte{nil, query[:len(query)-1], append(bytes.Clone(query), 0), make([]byte, len(query))} {
		if respond(packet, testPeer, testPrefix, pin) != nil || parseReply(query, packet, testPeer, testPrefix) != "" {
			t.Fatal("accepted malformed packet")
		}
	}
}

func TestOnlyDirectPrivateInterfaces(t *testing.T) {
	iface := net.Interface{Index: 2, Flags: net.FlagUp | net.FlagMulticast}
	for _, cidr := range []string{"10.0.0.1/8", "172.16.1.2/12", "192.168.1.1/24"} {
		if !eligible(iface, netip.MustParsePrefix(cidr)) {
			t.Error(cidr)
		}
	}
	for _, cidr := range []string{"10.0.0.1/0", "10.0.0.1/7", "192.168.1.1/15", "172.16.1.2/10", "192.168.1.0/24", "100.64.0.1/24", "127.0.0.1/8", "169.254.1.1/16", "203.0.113.3/24", "fd00::1/64", "192.168.0.1/32"} {
		if eligible(iface, netip.MustParsePrefix(cidr)) {
			t.Error("unsafe prefix", cidr)
		}
	}
	for _, flags := range []net.Flags{net.FlagLoopback, net.FlagPointToPoint} {
		bad := iface
		bad.Flags |= flags
		if eligible(bad, testPrefix) {
			t.Fatal("unsafe interface")
		}
	}
}

func TestDistinctManagerPinsRequireProvisioning(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	peers := []candidate{{address: testPeer.Addr(), pin: first}, {address: netip.MustParseAddr("10.0.0.6"), pin: first}}
	if matches, err := selectManagers(peers, ""); err != nil || len(matches) != 2 {
		t.Fatal("multi-homed single manager rejected", err)
	}
	peers = append(peers, candidate{address: testPeer.Addr(), pin: second})
	if _, err := selectManagers(peers, ""); err == nil {
		t.Fatal("ambiguous first contact")
	}
	matches, err := selectManagers(peers, second)
	if err != nil || len(matches) != 1 || matches[0].url() != "https://192.168.10.8:9845" || matches[0].pin != second {
		t.Fatal(matches, err)
	}
	if _, err := selectManagers(peers, strings.Repeat("c", 64)); err == nil {
		t.Fatal("fell back to untrusted manager")
	}
}

func TestCancelledBeforeDiscovery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pin := strings.Repeat("1", 64)
	if _, err := Find(ctx, pin); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := Serve(ctx, pin); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Find(t.Context(), ""); err == nil {
		t.Fatal("rediscovery without known pin")
	}
}

func TestMulticastReceiveFlags(t *testing.T) {
	if !validPacketFlags(0, group.Addr()) || !validPacketFlags(0, testPeer.Addr()) {
		t.Fatal("unflagged packets rejected")
	}
	if runtime.GOOS == "windows" {
		if !validPacketFlags(0x0800, group.Addr()) {
			t.Fatal("Winsock MSG_MCAST rejected")
		}
		if validPacketFlags(0x0800, testPeer.Addr()) || validPacketFlags(0x0900, group.Addr()) || validPacketFlags(0x0a00, group.Addr()) {
			t.Fatal("unexpected multicast or truncated message accepted")
		}
	}
}

func TestPacketInfoRejectsWrongInterfaceAndDestination(t *testing.T) {
	loop := netip.MustParseAddr("127.0.0.1")
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}
		conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(loop, 0)))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err = configureUDP(conn, iface.Index, listenMode); err != nil {
			t.Fatal(err)
		}
		if err = conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err = conn.WriteToUDP(make([]byte, 2048), conn.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
		if packet, _, err := readPacket(conn, iface.Index, loop); err != nil || packet != nil {
			t.Fatal("oversized datagram broke listener", err)
		}
		for _, scope := range []struct {
			index int
			dest  netip.Addr
			want  bool
		}{{iface.Index, loop, true}, {iface.Index + 1, loop, false}, {iface.Index, group.Addr(), false}} {
			if _, err = conn.WriteToUDP(newQuery(), conn.LocalAddr().(*net.UDPAddr)); err != nil {
				t.Fatal(err)
			}
			packet, _, err := readPacket(conn, scope.index, scope.dest)
			if err != nil || (len(packet) > 0) != scope.want {
				t.Fatal(scope, err)
			}
		}
		return
	}
	t.Skip("no IPv4 loopback")
}

func TestBoundedDiscoveryKeepsConflictingPin(t *testing.T) {
	first, second := strings.Repeat("1", 64), strings.Repeat("2", 64)
	var peers []candidate
	for index := 1; index <= 200; index++ {
		peers = collect(peers, candidate{address: netip.AddrFrom4([4]byte{10, 0, 0, byte(index)}), pin: first}, "")
	}
	if len(peers) > 128 {
		t.Fatal("unbounded candidate list")
	}
	peers = collect(peers, candidate{address: testPeer.Addr(), pin: second}, "")
	if _, err := selectManagers(peers, ""); err == nil {
		t.Fatal("dropped conflicting pin")
	}
	if len(collect(nil, candidate{address: testPeer.Addr(), pin: first}, second)) != 0 {
		t.Fatal("unmatched pin consumed capacity")
	}
}

func TestConcurrentJoinQueriesAreNotGloballyThrottled(t *testing.T) {
	var limit replyLimit
	now := time.Now()
	for index := 1; index <= 100; index++ {
		source := netip.AddrFrom4([4]byte{10, 0, 0, byte(index)})
		if !limit.allow(source, now) || limit.allow(source, now) {
			t.Fatal(source)
		}
	}
	if !limit.allow(netip.MustParseAddr("10.0.0.1"), now.Add(2*time.Second)) {
		t.Fatal("throttle did not expire")
	}
}

func TestHTTPSLocalPeerMatchesAssignedPrefix(t *testing.T) {
	lan := link{index: 1, prefix: testPrefix}
	local, remote := testPrefix.Addr(), testPeer.Addr()
	if !localPeer([]link{lan}, local, remote) || localPeer(nil, local, remote) || localPeer([]link{lan}, remote, local) || localPeer([]link{lan}, local, local) {
		t.Fatal("local address not pinned")
	}
	for _, bad := range []string{"192.168.10.0", "192.168.10.255", "192.168.11.1", "1.2.3.4", "::1"} {
		if localPeer([]link{lan}, local, netip.MustParseAddr(bad)) {
			t.Error(bad)
		}
	}
	if LocalPeer(netip.MustParseAddr("127.0.0.1"), remote) {
		t.Error("loopback is not a private LAN")
	}
}

func TestServeTracksChangesAndStopsWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	first := link{1, testPrefix}
	second := link{2, netip.MustParsePrefix("10.2.3.4/24")}
	started, stopped := make(chan link, 4), make(chan link, 4)
	updates := make(chan []link)
	done := make(chan struct{})
	go func() {
		supervise(ctx, time.Millisecond, func() []link {
			select {
			case value := <-updates:
				return value
			case <-ctx.Done():
				return nil
			}
		}, func(ctx context.Context, lan link) { started <- lan; <-ctx.Done(); stopped <- lan })
		close(done)
	}()
	syncLinks := func(lans ...link) {
		t.Helper()
		select {
		case updates <- lans:
		case <-ctx.Done():
			t.Fatal("sync timeout")
		}
	}
	want := func(events chan link, expected link) {
		t.Helper()
		select {
		case got := <-events:
			if got != expected {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal("worker timeout")
		}
	}
	syncLinks()
	syncLinks(first)
	want(started, first)
	syncLinks(first, second)
	want(started, second)
	syncLinks(second)
	want(stopped, first)
	syncLinks()
	want(stopped, second)
	syncLinks(first)
	want(started, first)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("workers not stopped")
	}
	if len(started) != 0 || len(stopped) != 1 {
		t.Fatal("unexpected worker lifecycle")
	}
}

func TestServeReplacesFailedListener(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	lan := link{1, testPrefix}
	attempts := make(chan struct{}, 2)
	supervise(ctx, time.Millisecond, func() []link { return []link{lan} }, func(context.Context, link) {
		attempts <- struct{}{}
		if len(attempts) == 2 {
			cancel()
		}
	})
	if len(attempts) != 2 {
		t.Fatal("listener not replaced")
	}
}

package discovery

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

func TestRejectUnselectedInterface(test *testing.T) {
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := Discover(ctx, 1, testLAN); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	if _, err := Discover(test.Context(), 0, testLAN); err == nil {
		test.Fatal("accepted default interface")
	}
	iface := net.Interface{Index: 7, Flags: net.FlagUp | net.FlagMulticast}
	assigned := []net.Addr{&net.IPNet{IP: net.ParseIP("192.0.2.17"), Mask: net.CIDRMask(24, 32)}}
	if !assignedTo(iface, assigned, testLAN) {
		test.Fatal("missing assigned address")
	}
	for _, raw := range []string{"192.0.2.17/16", "192.0.2.0/24", "192.0.2.18/24", "192.0.2.17/0", "::1/128"} {
		if assignedTo(iface, assigned, netip.MustParsePrefix(raw)) {
			test.Error("accepted", raw)
		}
	}
	iface.Flags = net.FlagMulticast
	if assignedTo(iface, assigned, testLAN) {
		test.Fatal("accepted down interface")
	}
}

func TestSingleQueryAndScopedCollection(test *testing.T) {
	var query []byte
	var sends, reads int
	send := func(packet []byte, target netip.AddrPort) (int, error) {
		sends++
		if target.String() != "239.255.68.36:45836" {
			test.Fatal("unexpected target", target)
		}
		query = bytes.Clone(packet)
		return len(packet), nil
	}
	read := func() ([]byte, netip.AddrPort, error) {
		reads++
		packet := append(bytes.Clone(query[:headerSize]), guestIdentity...)
		switch reads {
		case 1, 2:
			return packet, testSource, nil
		case 3:
			return packet, netip.MustParseAddrPort("192.0.2.4:33201"), nil
		case 4:
			return packet, netip.MustParseAddrPort("192.0.3.8:9800"), nil
		default:
			return nil, netip.AddrPort{}, os.ErrDeadlineExceeded
		}
	}
	peers, err := exchange(test.Context(), testLAN, send, read)
	if err != nil || sends != 1 || len(peers) != 2 || peers[0].IP != "192.0.2.4" || peers[1].IP != "192.0.2.19" {
		test.Fatalf("sends=%d peers=%v err=%v", sends, peers, err)
	}
}

func TestLoopbackPacketInfo(test *testing.T) {
	loop := netip.MustParseAddr("127.0.0.1")
	interfaces, err := net.Interfaces()
	if err != nil {
		test.Fatal(err)
	}
	var index int
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 && iface.Flags&net.FlagUp != 0 {
			addresses, err := iface.Addrs()
			if err != nil {
				test.Fatal(err)
			}
			for _, address := range addresses {
				if prefix, err := netip.ParsePrefix(address.String()); err == nil && prefix.Addr() == loop {
					index = iface.Index
				}
			}
		}
	}
	if index == 0 {
		test.Skip("IPv4 loopback unavailable")
	}
	reply, err := localSocket(index, loop, false)
	if err != nil {
		test.Fatal(err)
	}
	defer reply.Close()
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(loop, 0)))
	if err != nil {
		test.Fatal(err)
	}
	defer conn.Close()
	if err := configure(conn, index, true); err != nil {
		test.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		test.Fatal(err)
	}
	local := conn.LocalAddr().(*net.UDPAddr).AddrPort()
	if _, err := conn.WriteToUDPAddrPort([]byte("local"), local); err != nil {
		test.Fatal(err)
	}
	packet, source, err := reader(conn, index, loop)()
	if err != nil || source != local || string(packet) != "local" {
		test.Fatalf("loopback metadata: %q %v %v", packet, source, err)
	}
	for _, mismatch := range []struct {
		index int
		ip    netip.Addr
	}{{index + 1, loop}, {index, group.Addr()}} {
		if _, err := conn.WriteToUDPAddrPort([]byte("wrong scope"), local); err != nil {
			test.Fatal(err)
		}
		if packet, _, err := reader(conn, mismatch.index, mismatch.ip)(); err != nil || len(packet) != 0 {
			test.Fatal("accepted wrong interface or destination", err)
		}
	}
}

func TestGuestoolInterfaceChoice(test *testing.T) {
	iface := net.Interface{Index: 5, Flags: net.FlagUp | net.FlagMulticast}
	addresses := []net.Addr{
		&net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("192.0.2.17"), Mask: net.CIDRMask(24, 32)},
	}
	if prefix, err := selectLAN(iface, addresses); err != nil || prefix != testLAN {
		test.Fatal(prefix, err)
	}
	addresses = append(addresses, &net.IPNet{IP: net.ParseIP("198.51.100.4"), Mask: net.CIDRMask(24, 32)})
	if _, err := selectLAN(iface, addresses); err == nil {
		test.Fatal("silently picked one of several subnets")
	}
	if _, err := selectLAN(iface, addresses[:1]); err == nil {
		test.Fatal("no IPv4 address")
	}
	if err := ServeGuestool(test.Context(), ""); err == nil {
		test.Fatal("accepted default interface")
	}
}

func TestResponderOnlyRepliesToValidMulticast(test *testing.T) {
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	var reads, sends int
	query := newQuery()
	read := func() ([]byte, netip.AddrPort, error) {
		reads++
		switch reads {
		case 1:
			return nil, netip.AddrPort{}, nil
		case 2:
			return query, netip.MustParseAddrPort("198.51.100.12:65432"), nil
		case 3:
			return query, testSource, nil
		default:
			cancel()
			return nil, netip.AddrPort{}, net.ErrClosed
		}
	}
	send := func(packet []byte, to netip.AddrPort) error {
		sends++
		if to != testSource || len(packet) > 64 {
			test.Fatal("unexpected reply", to)
		}
		return nil
	}
	if err := respond(ctx, testLAN, read, send); err != nil || sends != 1 {
		test.Fatal(sends, err)
	}
}

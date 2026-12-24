package discovery

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"time"
)

var errInterface = errors.New("discovery: select an active multicast interface and its assigned IPv4 prefix")

func assignedTo(iface net.Interface, addresses []net.Addr, prefix netip.Prefix) bool {
	if iface.Index <= 0 || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || !host(prefix, prefix.Addr()) {
		return false
	}
	for _, address := range addresses {
		if local, err := netip.ParsePrefix(address.String()); err == nil && local == prefix {
			return true
		}
	}
	return false
}

func Discover(ctx context.Context, ifaceIndex int, prefix netip.Prefix) ([]Peer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ifaceIndex <= 0 {
		return nil, errInterface
	}
	iface, err := net.InterfaceByIndex(ifaceIndex)
	if err != nil {
		return nil, err
	}
	addresses, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	if !assignedTo(*iface, addresses, prefix) {
		return nil, errInterface
	}
	conn, err := localSocket(ifaceIndex, prefix.Addr(), true)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := conn.SetDeadline(time.Now().Add(600 * time.Millisecond)); err != nil {
		return nil, err
	}
	return exchange(ctx, prefix, conn.WriteToUDPAddrPort, reader(conn, ifaceIndex, prefix.Addr()))
}

type readPacket func() ([]byte, netip.AddrPort, error)

func exchange(ctx context.Context, prefix netip.Prefix, send func([]byte, netip.AddrPort) (int, error), read readPacket) ([]Peer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := newQuery()
	if _, err := send(query, group); err != nil {
		return nil, cmp.Or(ctx.Err(), err)
	}
	type key struct {
		ip   netip.Addr
		kind string
	}
	seen := make(map[key]bool)
	var peers []Peer
	for len(peers) < 1024 {
		packet, source, err := read()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			return nil, err
		}
		peer, ok := parseReply(query, packet, source, prefix)
		identity := key{source.Addr(), peer.Kind}
		if ok && !seen[identity] {
			seen[identity] = true
			peers = append(peers, peer)
		}
	}
	slices.SortFunc(peers, func(left, right Peer) int {
		return cmp.Or(netip.MustParseAddr(left.IP).Compare(netip.MustParseAddr(right.IP)), cmp.Compare(left.Kind, right.Kind))
	})
	return peers, nil
}

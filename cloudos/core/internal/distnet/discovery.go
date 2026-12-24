package distnet

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"time"
)

const (
	discoveryMagic  = "cloudos-distnet/1\x00"
	discoverySize   = 1024
	maxDatagram     = 65535
	discoveryWindow = 600 * time.Millisecond
)

var discoveryGroup = netip.MustParseAddrPort("239.255.68.36:45836")

func (node *Node) listenDiscovery(join func(netip.Addr) (*net.UDPConn, error)) error {
	group, err := join(node.lan.Addr())
	if err != nil {
		return fmt.Errorf("distnet: listen for discovery on %s: %w", node.iface.Name, err)
	}
	reply, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(node.bind, 0)))
	if err != nil {
		_ = group.Close()
		return err
	}
	node.group, node.reply = group, reply
	return nil
}

func (node *Node) respondDiscovery() {
	public, err := json.Marshal(node.self)
	if err != nil || len(discoveryMagic)+16+len(public) > discoverySize {
		return
	}
	var packet [maxDatagram]byte
	for {
		length, source, err := node.group.ReadFromUDPAddrPort(packet[:])
		if err != nil {
			return
		}
		if length != discoverySize || source.Port() == 0 || !node.onLink(source.Addr()) ||
			!bytes.HasPrefix(packet[:length], []byte(discoveryMagic)) || !allZero(packet[len(discoveryMagic)+16:length]) {
			continue
		}
		response := append(packet[:len(discoveryMagic)+16:len(discoveryMagic)+16], public...)
		_ = node.reply.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		_, _ = node.reply.WriteToUDPAddrPort(response, source)
	}
}

// Discover sends one link-local multicast query on the selected interface and
// returns only the untrusted identities of opt-in responders.
func (node *Node) Discover(ctx context.Context) ([]Peer, error) {
	window, cancel := context.WithTimeout(ctx, min(discoveryWindow, node.timeout))
	defer cancel()
	select {
	case node.outbound <- struct{}{}:
		defer func() { <-node.outbound }()
	case <-window.Done():
		return nil, window.Err()
	case <-node.ctx.Done():
		return nil, node.ctx.Err()
	}
	if err := node.ctx.Err(); err != nil {
		return nil, err
	}
	if err := window.Err(); err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(node.bind, 0)))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(node.ctx, func() { _ = conn.Close() })
	defer stop()
	stop = context.AfterFunc(window, func() { _ = conn.Close() })
	defer stop()
	if err := discoverySender(conn, node.lan.Addr()); err != nil {
		return nil, err
	}
	var query [discoverySize]byte
	copy(query[:], discoveryMagic)
	prefix := query[:len(discoveryMagic)+16]
	if _, err := rand.Read(prefix[len(discoveryMagic):]); err != nil {
		return nil, err
	}
	if _, err := conn.WriteToUDPAddrPort(query[:], discoveryGroup); err != nil {
		return nil, err
	}
	peers := make(map[string]Peer)
	var packet [maxDatagram]byte
	for len(peers) < maxEntries {
		length, source, err := conn.ReadFromUDPAddrPort(packet[:])
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if node.ctx.Err() != nil {
				return nil, node.ctx.Err()
			}
			if errors.Is(window.Err(), context.DeadlineExceeded) {
				break
			}
			return nil, err
		}
		if length <= len(prefix) || length > discoverySize || !bytes.HasPrefix(packet[:length], prefix) {
			continue
		}
		var peer Peer
		if json.Unmarshal(packet[len(prefix):length], &peer) != nil || !node.validPeer(peer) {
			continue
		}
		endpoint, _ := parsePeerAddr(peer)
		if source.Addr() != endpoint.Addr() {
			continue
		}
		peers[peer.Pin] = peer
	}
	result := make([]Peer, 0, len(peers))
	for _, peer := range peers {
		result = append(result, peer)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].Pin < result[right].Pin })
	return result, nil
}

func allZero(data []byte) bool {
	for _, octet := range data {
		if octet != 0 {
			return false
		}
	}
	return true
}

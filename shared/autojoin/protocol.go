package autojoin

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"slices"
	"time"
)

const magic = "cloudos-autojoin/1\x00"
const headerSize = len(magic) + 16
const packetSize = headerSize + sha256.Size

var group = netip.MustParseAddrPort("239.255.68.37:45837")
var errDiscovery = errors.New("autojoin: no verified local manager available")

type link struct {
	index  int
	prefix netip.Prefix
}

type candidate struct {
	link
	address netip.Addr
	pin     string
}

func (manager candidate) url() string { return "https://" + manager.address.String() + ":9845" }

func privateHost(prefix netip.Prefix, address netip.Addr) bool {
	if !address.Is4() || !address.IsPrivate() || !prefix.Contains(address) || prefix.Bits() > 31 {
		return false
	}
	minimum := 16
	switch address.As4()[0] {
	case 10:
		minimum = 8
	case 172:
		minimum = 12
	}
	if prefix.Bits() < minimum {
		return false
	}
	if prefix.Bits() == 31 {
		return true
	}
	mask := ^uint32(0) >> prefix.Bits()
	octets := address.As4()
	part := binary.BigEndian.Uint32(octets[:]) & mask
	return part != 0 && part != mask
}

func eligible(iface net.Interface, prefix netip.Prefix) bool {
	const needed = net.FlagUp | net.FlagMulticast
	return iface.Index > 0 && iface.Flags&needed == needed && iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) == 0 && privateHost(prefix, prefix.Addr())
}

func validPeer(prefix netip.Prefix, source netip.AddrPort) bool {
	return source.Port() != 0 && prefix.Addr() != source.Addr() && privateHost(prefix, prefix.Addr()) && privateHost(prefix, source.Addr())
}

func LocalPeer(local, remote netip.Addr) bool {
	return localPeer(links(), local, remote)
}

func localPeer(interfaces []link, local, remote netip.Addr) bool {
	for _, lan := range interfaces {
		if lan.prefix.Addr() == local && local != remote && privateHost(lan.prefix, local) && privateHost(lan.prefix, remote) {
			return true
		}
	}
	return false
}

type replyLimit struct {
	reset time.Time
	seen  map[netip.Addr]bool
}

func (limit *replyLimit) allow(source netip.Addr, now time.Time) bool {
	if !now.Before(limit.reset) {
		limit.seen = make(map[netip.Addr]bool)
		limit.reset = now.Add(time.Second)
	}
	if limit.seen[source] || len(limit.seen) >= 1024 {
		return false
	}
	limit.seen[source] = true
	return true
}

func collect(peers []candidate, peer candidate, pin string) []candidate {
	if pin != "" && peer.pin != pin {
		return peers
	}
	if len(peers) > 0 && peer.pin != peers[0].pin {
		return []candidate{peers[0], peer}
	}
	if len(peers) < 128 && !slices.Contains(peers, peer) {
		return append(peers, peer)
	}
	return peers
}

func newQuery() []byte {
	data := make([]byte, packetSize)
	copy(data, magic)
	rand.Read(data[len(magic):headerSize])
	return data
}

func respond(query []byte, source netip.AddrPort, prefix netip.Prefix, pin string) []byte {
	if len(query) != packetSize || string(query[:len(magic)]) != magic || [32]byte(query[headerSize:]) != [32]byte{} || !validPeer(prefix, source) || !validPin(pin) {
		return nil
	}
	answer := bytes.Clone(query)
	hex.Decode(answer[headerSize:], []byte(pin))
	return answer
}

func parseReply(query, answer []byte, source netip.AddrPort, prefix netip.Prefix) string {
	if len(query) != packetSize || len(answer) != packetSize || !bytes.Equal(query[:headerSize], answer[:headerSize]) || !validPeer(prefix, source) || [32]byte(answer[headerSize:]) == [32]byte{} {
		return ""
	}
	return hex.EncodeToString(answer[headerSize:])
}

func selectManagers(peers []candidate, pin string) ([]candidate, error) {
	var found []candidate
	for _, peer := range peers {
		if !validPin(peer.pin) || pin != "" && peer.pin != pin {
			continue
		}
		if len(found) > 0 && peer.pin != found[0].pin {
			return nil, errors.New("autojoin: multiple manager identities; provision a certificate fingerprint")
		}
		if !slices.Contains(found, peer) {
			found = append(found, peer)
		}
	}
	if len(found) == 0 {
		return nil, errDiscovery
	}
	slices.SortFunc(found, func(left, right candidate) int { return left.address.Compare(right.address) })
	return found, nil
}

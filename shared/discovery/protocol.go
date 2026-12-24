package discovery

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Peer struct {
	Name, IP, Kind string
}

const (
	magic         = "cloudos-distnet/1\x00"
	headerSize    = len(magic) + 16
	querySize     = 1024
	guestIdentity = `{"kind":"Guestool"}`
)

var group = netip.MustParseAddrPort("239.255.68.36:45836")

func newQuery() []byte {
	packet := make([]byte, querySize)
	copy(packet, magic)
	rand.Read(packet[len(magic):headerSize])
	return packet
}

func host(prefix netip.Prefix, ip netip.Addr) bool {
	if !ip.Is4() || prefix.Bits() <= 0 || !prefix.Contains(ip) || prefix.Addr().IsLoopback() != ip.IsLoopback() {
		return false
	}
	octets := ip.As4()
	if octets[0] == 0 || octets[0] >= 224 {
		return false
	}
	if prefix.Bits() >= 31 {
		return true
	}
	mask := ^uint32(0) >> prefix.Bits()
	part := binary.BigEndian.Uint32(octets[:]) & mask
	return part != 0 && part != mask
}

func validSource(prefix netip.Prefix, source netip.AddrPort) bool {
	return source.Port() != 0 && source.Addr() != prefix.Addr() && host(prefix, source.Addr())
}

func parseReply(query, packet []byte, source netip.AddrPort, prefix netip.Prefix) (Peer, bool) {
	if !validSource(prefix, source) || len(query) != querySize || len(packet) <= headerSize || len(packet) > querySize || !bytes.Equal(packet[:headerSize], query[:headerSize]) {
		return Peer{}, false
	}
	body := packet[headerSize:]
	if string(body) == guestIdentity {
		return Peer{Name: "Guestool", IP: source.Addr().String(), Kind: "Guestool"}, true
	}
	var device struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		Pin     string `json:"pin"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(body) || decoder.Decode(&device) != nil || decoder.InputOffset() != int64(len(body)) || len(device.Name) > 128 ||
		strings.ContainsFunc(device.Name, func(char rune) bool { return unicode.IsControl(char) || unicode.Is(unicode.Cf, char) }) ||
		len(device.Pin) != 64 || strings.Trim(device.Pin, "0123456789abcdef") != "" {
		return Peer{}, false
	}
	endpoint, err := netip.ParseAddrPort(device.Address)
	if err != nil || endpoint.Port() == 0 || endpoint.Addr() != source.Addr() || endpoint.String() != device.Address {
		return Peer{}, false
	}
	return Peer{Name: device.Name, IP: source.Addr().String(), Kind: "CloudOS"}, true
}

type rateLimit struct {
	next   time.Time
	recent map[netip.Addr]time.Time
}

func (limit *rateLimit) reply(packet []byte, source netip.AddrPort, prefix netip.Prefix, now time.Time) []byte {
	if len(packet) != querySize || !validSource(prefix, source) || now.Before(limit.next) || now.Before(limit.recent[source.Addr()]) || !bytes.HasPrefix(packet, []byte(magic)) {
		return nil
	}
	for _, value := range packet[headerSize:] {
		if value != 0 {
			return nil
		}
	}
	if limit.recent == nil {
		limit.recent = make(map[netip.Addr]time.Time)
	}
	for addr, until := range limit.recent {
		if !now.Before(until) {
			delete(limit.recent, addr)
		}
	}
	limit.next = now.Add(100 * time.Millisecond)
	limit.recent[source.Addr()] = now.Add(time.Second)
	return append(packet[:headerSize:headerSize], guestIdentity...)
}

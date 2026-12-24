package discovery

import (
	"bytes"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var testLAN = netip.MustParsePrefix("192.0.2.17/24")
var testSource = netip.MustParseAddrPort("192.0.2.19:59000")

func TestDistnetWireAndReplyCorrelation(test *testing.T) {
	const wireMagic = "cloudos-distnet/1\x00"
	const header = len(wireMagic) + 16
	query, other := newQuery(), newQuery()
	if len(query) != 1024 || string(query[:len(wireMagic)]) != wireMagic || bytes.Equal(query, other) || !bytes.Equal(query[header:], make([]byte, 1024-header)) {
		test.Fatal("invalid or repeated distnet query")
	}
	cloud := fmt.Sprintf(`{"name":"教室 01","address":"192.0.2.19:45836","pin":"%s"}`, strings.Repeat("a", 64))
	packet := append(bytes.Clone(query[:header]), cloud...)
	got, ok := parseReply(query, packet, testSource, testLAN)
	if !ok || got != (Peer{Name: "教室 01", IP: "192.0.2.19", Kind: "CloudOS"}) {
		test.Fatalf("distnet receiver not recognized: %+v", got)
	}
	if _, ok := parseReply(other, packet, testSource, testLAN); ok {
		test.Fatal("wrong nonce accepted")
	}
	for _, source := range []string{"192.0.2.20:123", "192.0.2.19:0", "198.51.100.5:123"} {
		if _, ok := parseReply(query, packet, netip.MustParseAddrPort(source), testLAN); ok {
			test.Fatal("accepted source", source)
		}
	}
	for _, invalid := range []string{
		"", cloud + "{}", strings.Replace(cloud, ":45836", ":0", 1), strings.Replace(cloud, "教室 01", `bad\u202e`, 1),
		strings.Replace(cloud, "aaa", "AAA", 1), strings.Replace(cloud, "aaa", "a", 1),
		strings.Replace(cloud, "教室 01", strings.Repeat("x", 129), 1), cloud + strings.Repeat(" ", 1024),
		`{"kind":"Guestool","token":"forbidden"}`, `{"kind":"Unknown"}`,
	} {
		if _, ok := parseReply(query, append(bytes.Clone(query[:header]), invalid...), testSource, testLAN); ok {
			test.Errorf("accepted malformed body: %.45s", invalid)
		}
	}
}

func TestGuestoolMinimalReplyAndScope(test *testing.T) {
	query := newQuery()
	now := time.Unix(1000, 0)
	var limiter rateLimit
	for _, source := range []string{"192.0.2.0:34", "192.0.2.255:34", "192.0.2.17:34", "192.0.2.19:0", "192.0.3.1:34", "127.0.0.1:34", "224.0.0.1:34", "[::1]:34"} {
		if limiter.reply(query, netip.MustParseAddrPort(source), testLAN, now) != nil {
			test.Fatal("replied to", source)
		}
	}
	badPadding := bytes.Clone(query)
	badPadding[1023] = 1
	for _, invalid := range [][]byte{nil, query[:1023], append(bytes.Clone(query), 0), make([]byte, 1024), badPadding} {
		if limiter.reply(invalid, testSource, testLAN, now) != nil {
			test.Fatal("malformed request elicited response")
		}
	}
	packet := limiter.reply(query, testSource, testLAN, now)
	want := append(bytes.Clone(query[:len("cloudos-distnet/1\x00")+16]), `{"kind":"Guestool"}`...)
	if !bytes.Equal(packet, want) || len(packet) > 64 {
		test.Fatalf("unexpected reply: %q", packet)
	}
	peer, ok := parseReply(query, packet, testSource, testLAN)
	if !ok || peer != (Peer{Name: "Guestool", IP: "192.0.2.19", Kind: "Guestool"}) {
		test.Fatalf("bad Guestool identity: %+v", peer)
	}
	if _, ok := parseReply(newQuery(), packet, testSource, testLAN); ok {
		test.Fatal("replay accepted")
	}
	if _, ok := parseReply(query, packet, netip.MustParseAddrPort("198.51.100.1:55"), testLAN); ok {
		test.Fatal("off-link reply accepted")
	}
	if limiter.reply(query, netip.MustParseAddrPort("192.0.2.21:45"), testLAN, now) != nil {
		test.Fatal("no global rate limit")
	}
	if limiter.reply(newQuery(), netip.MustParseAddrPort("192.0.2.19:45"), testLAN, now.Add(time.Second/2)) != nil {
		test.Fatal("source port bypassed rate limit")
	}
	if limiter.reply(newQuery(), testSource, testLAN, now.Add(time.Second)) == nil {
		test.Fatal("rate limit did not recover")
	}
}

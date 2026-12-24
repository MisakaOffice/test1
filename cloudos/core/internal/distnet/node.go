package distnet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultTimeout  = 15 * time.Second
	maxEntries      = 256
	maxNameBytes    = 128
	controlSlots    = 128
	bulkSlots       = 16
	connectionSlots = 320
	outboundSlots   = 8
)

// Node is an explicitly started, in-memory LAN transport endpoint.
type Node struct {
	self         Peer
	bind         netip.Addr
	lan          netip.Prefix
	iface        net.Interface
	timeout      time.Duration
	cert         tls.Certificate
	key          ed25519.PrivateKey
	handlers     Handlers
	summary      func() []byte
	server       *http.Server
	listener     net.Listener
	group        *net.UDPConn
	reply        *net.UDPConn
	discoveryErr error
	ctx          context.Context
	stop         context.CancelFunc
	closed       sync.Once
	outbound     chan struct{}
	control      chan struct{}
	bulk         chan struct{}

	mu       sync.Mutex
	incoming map[string]pairingRecord
	outgoing map[string]pairingRecord
	retired  map[string]pairingRecord
	grants   map[grantKey]Peer
	rosters  map[Session]publishedRoster
}

type grantKey struct {
	pin     string
	session Session
}

// Start enables TLS on one concrete IPv4 address and optionally listens for
// discovery queries on the corresponding interface.
func Start(cfg Config) (*Node, error) {
	return start(cfg, joinDiscovery)
}

func start(cfg Config, join func(netip.Addr) (*net.UDPConn, error)) (*Node, error) {
	if cfg.Port < 0 || cfg.Port > 65535 || !validText(cfg.Name, maxNameBytes) || cfg.Timeout < 0 || cfg.Timeout > time.Minute {
		return nil, fmt.Errorf("distnet: invalid node configuration")
	}
	iface, lan, err := boundInterface(cfg.BindIP, cfg.Interface)
	if err != nil {
		return nil, err
	}
	cert, key, pin, err := newIdentity()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(cfg.BindIP.String(), strconv.Itoa(cfg.Port)))
	if err != nil {
		return nil, err
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}
	ctx, stop := context.WithCancel(context.Background())
	node := &Node{
		self: Peer{Name: cfg.Name, Address: listener.Addr().String(), Pin: pin},
		bind: cfg.BindIP, lan: lan, iface: iface, timeout: cfg.Timeout,
		cert: cert, key: key, handlers: cfg.Handlers, summary: cfg.Summary, ctx: ctx, stop: stop,
		listener: listener,
		incoming: make(map[string]pairingRecord), outgoing: make(map[string]pairingRecord), retired: make(map[string]pairingRecord), grants: make(map[grantKey]Peer),
		rosters:  make(map[Session]publishedRoster),
		outbound: make(chan struct{}, outboundSlots), control: make(chan struct{}, controlSlots), bulk: make(chan struct{}, bulkSlots),
	}
	if cfg.Advertise {
		node.discoveryErr = node.listenDiscovery(join)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	node.server = &http.Server{
		Handler: http.HandlerFunc(node.serve), Protocols: protocols,
		ReadHeaderTimeout: min(3*time.Second, cfg.Timeout), ReadTimeout: cfg.Timeout, WriteTimeout: cfg.Timeout,
		MaxHeaderBytes: 8 << 10, BaseContext: func(net.Listener) context.Context { return ctx },
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
			ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
			VerifyConnection: func(state tls.ConnectionState) error {
				_, err := identityPin(state)
				return err
			},
		},
	}
	node.server.SetKeepAlivesEnabled(false)
	limited := &boundedListener{Listener: listener, slots: make(chan struct{}, connectionSlots)}
	go func() { _ = node.server.ServeTLS(limited, "", "") }()
	if node.group != nil {
		go node.respondDiscovery()
	}
	return node, nil
}

func (node *Node) Peer() Peer { return node.self }

// DiscoveryError reports why receiver advertising could not start. TLS and
// explicit-address pairing remain available on the selected interface.
func (node *Node) DiscoveryError() error { return node.discoveryErr }

// Close stops discovery, closes connections, and cancels active handler contexts.
func (node *Node) Close() error {
	var closeErr error
	node.closed.Do(func() {
		node.stop()
		if node.group != nil {
			_ = node.group.Close()
			_ = node.reply.Close()
		}
		closeErr = node.server.Close()
		_ = node.listener.Close()
	})
	return closeErr
}

func boundInterface(ip netip.Addr, name string) (net.Interface, netip.Prefix, error) {
	if !validIP(ip) {
		return net.Interface{}, netip.Prefix{}, fmt.Errorf("distnet: select a concrete IPv4 bind address")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return net.Interface{}, netip.Prefix{}, err
	}
	for _, iface := range ifaces {
		if (name != "" && name != iface.Name) || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err == nil && (prefix.Addr() == ip || iface.Flags&net.FlagLoopback != 0 && ip.IsLoopback() && prefix.Addr().IsLoopback() && prefix.Contains(ip)) {
				return iface, prefix, nil
			}
		}
	}
	return net.Interface{}, netip.Prefix{}, fmt.Errorf("distnet: %s is not assigned to the selected up interface", ip)
}

func validIP(ip netip.Addr) bool {
	return ip.Is4() && (ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsGlobalUnicast())
}

func (node *Node) onLink(ip netip.Addr) bool {
	if !validIP(ip) || !node.lan.Contains(ip) || ip.IsLoopback() != node.bind.IsLoopback() {
		return false
	}
	if bits := node.lan.Bits(); bits < 31 && !ip.IsLoopback() {
		octets := ip.As4()
		mask := uint32(1)<<(32-bits) - 1
		addr := uint32(octets[0])<<24 | uint32(octets[1])<<16 | uint32(octets[2])<<8 | uint32(octets[3])
		if host := addr & mask; host == 0 || host == mask {
			return false
		}
	}
	return true
}

func (node *Node) validPeer(peer Peer) bool {
	addr, err := parsePeerAddr(peer)
	return err == nil && node.onLink(addr.Addr()) && peer.Pin != node.self.Pin
}

func parsePeerAddr(peer Peer) (netip.AddrPort, error) {
	addr, err := netip.ParseAddrPort(peer.Address)
	if err != nil || addr.Port() == 0 || addr.String() != peer.Address || !validIP(addr.Addr()) || !validText(peer.Name, maxNameBytes) || !validDigest(peer.Pin) {
		return netip.AddrPort{}, fmt.Errorf("distnet: invalid peer endpoint or pin")
	}
	return addr, nil
}

func validText(val string, limit int) bool {
	return len(val) <= limit && utf8.ValidString(val) && !strings.ContainsFunc(val, func(char rune) bool {
		return unicode.IsControl(char) || unicode.Is(unicode.Cf, char)
	})
}

func validSession(session Session) bool {
	return session.ID != "" && validText(session.ID, 128) && validDigest(session.ManifestSHA256) &&
		len(session.Preview) <= MaxPreviewBytes && (session.Preview == "" || utf8.ValidString(session.Preview) && json.Valid([]byte(session.Preview)))
}

func sha(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func validDigest(value string) bool {
	return len(value) == sha256.Size*2 && !strings.ContainsFunc(value, func(char rune) bool {
		return (char < '0' || char > '9') && (char < 'a' || char > 'f')
	})
}

func newIdentity() (tls.Certificate, ed25519.PrivateKey, string, error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: serial.Add(serial, big.NewInt(1)), NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, key, sha(leaf.RawSubjectPublicKeyInfo), nil
}

func identityPin(state tls.ConnectionState) (string, error) {
	if len(state.PeerCertificates) != 1 {
		return "", ErrIntegrity
	}
	cert := state.PeerCertificates[0]
	_, edKey := cert.PublicKey.(ed25519.PublicKey)
	now := time.Now()
	if !edKey || now.Before(cert.NotBefore) || now.After(cert.NotAfter) || cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return "", ErrIntegrity
	}
	return sha(cert.RawSubjectPublicKeyInfo), nil
}

type boundedListener struct {
	net.Listener
	slots chan struct{}
}

func (listener *boundedListener) Accept() (net.Conn, error) {
	for {
		conn, err := listener.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case listener.slots <- struct{}{}:
			return &boundedConn{Conn: conn, slots: listener.slots}, nil
		default:
			_ = conn.Close()
		}
	}
}

type boundedConn struct {
	net.Conn
	slots chan struct{}
	once  sync.Once
}

func (conn *boundedConn) Close() error {
	err := conn.Conn.Close()
	conn.once.Do(func() { <-conn.slots })
	return err
}

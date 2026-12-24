package distnet

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"
)

const (
	wirePrefix      = "/distnet/v1"
	maxRequestBytes = 32<<10 + 2*MaxEventBytes
)

type wireRequest struct {
	Session      Session `json:"session"`
	InvitationID string  `json:"invitationId,omitempty"`
	Peer         Peer    `json:"peer,omitzero"`
	Digest       string  `json:"digest,omitempty"`
	Payload      []byte  `json:"payload,omitempty"`
}

type hello struct {
	Peer    Peer   `json:"peer"`
	Summary []byte `json:"summary,omitempty"`
}

// Probe retrieves opt-in public status without approving or trusting the peer.
// The returned fingerprint must be compared independently before pairing.
func (node *Node) Probe(ctx context.Context, address string) (Peer, []byte, error) {
	if ip, err := netip.ParseAddr(address); err == nil && ip.Is4() {
		address = netip.AddrPortFrom(ip, DefaultPort).String()
	}
	var info hello
	err := node.exchange(ctx, Peer{Address: address}, http.MethodGet, "/hello", nil, func(response *http.Response) error {
		pin, err := identityPin(*response.TLS)
		if err != nil {
			return err
		}
		if err := readJSON(response.Body, 2*MaxSummaryBytes+1024, &info); err != nil {
			return err
		}
		if !node.validPeer(info.Peer) || info.Peer.Pin != pin || info.Peer.Address != address || len(info.Summary) > MaxSummaryBytes {
			return ErrIntegrity
		}
		return nil
	})
	if err != nil {
		return Peer{}, nil, err
	}
	return info.Peer, info.Summary, nil
}

func (node *Node) serve(writer http.ResponseWriter, request *http.Request) {
	source, err := netip.ParseAddrPort(request.RemoteAddr)
	if err != nil || !node.onLink(source.Addr()) || request.TLS == nil {
		writeError(writer, ErrUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), node.timeout)
	defer cancel()
	if request.URL.Path != wirePrefix+"/block" && request.URL.Path != wirePrefix+"/manifest" {
		select {
		case node.control <- struct{}{}:
			defer func() { <-node.control }()
		default:
			writeError(writer, ErrBusy)
			return
		}
	}
	if request.Method == http.MethodGet && request.URL.Path == wirePrefix+"/hello" {
		var data []byte
		if node.summary != nil {
			data = node.summary()
			if len(data) > MaxSummaryBytes {
				writeError(writer, nil)
				return
			}
		}
		writeJSON(writer, hello{Peer: node.self, Summary: data})
		return
	}
	if request.Method != http.MethodPost {
		writeError(writer, ErrNotFound)
		return
	}
	pin := sha(request.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo)
	var input wireRequest
	if err := readJSON(request.Body, maxRequestBytes, &input); err != nil || !validSession(input.Session) {
		http.Error(writer, "invalid request", http.StatusBadRequest)
		return
	}
	switch request.URL.Path {
	case wirePrefix + "/invite", wirePrefix + "/pairing":
		if !validDigest(input.InvitationID) {
			http.Error(writer, "invalid invitation", http.StatusBadRequest)
			return
		}
		var state PairingState
		var err error
		if request.URL.Path == wirePrefix+"/invite" {
			state, err = node.receiveInvitation(input, pin, source.Addr())
		} else {
			state, err = node.receivePairingStatus(input, pin, source.Addr())
		}
		if err != nil {
			writeError(writer, err)
			return
		}
		writeJSON(writer, state)
	default:
		peer, allowed := node.granted(pin, input.Session, source.Addr())
		if !allowed {
			writeError(writer, ErrUnauthorized)
			return
		}
		node.serveContent(ctx, writer, request.URL.Path, peer, input)
	}
}

func (node *Node) serveContent(ctx context.Context, writer http.ResponseWriter, path string, peer Peer, input wireRequest) {
	if path == wirePrefix+"/block" || path == wirePrefix+"/manifest" {
		select {
		case node.bulk <- struct{}{}:
			defer func() { <-node.bulk }()
		case <-ctx.Done():
			writeError(writer, ctx.Err())
			return
		}
		addr, _ := parsePeerAddr(peer)
		if _, allowed := node.granted(peer.Pin, input.Session, addr.Addr()); !allowed {
			writeError(writer, ErrUnauthorized)
			return
		}
	}
	var err error
	switch path {
	case wirePrefix + "/roster":
		node.serveRoster(writer, peer, input.Session)
		return
	case wirePrefix + "/manifest":
		if node.handlers.Manifest == nil {
			break
		}
		var manifest SignedManifest
		manifest, err = node.handlers.Manifest(ctx, peer, input.Session)
		if err == nil {
			err = verifyManifest(manifest, input.Session.ManifestSHA256, "")
		}
		if err == nil {
			writeBytes(writer, manifest.PublicKey, manifest.Signature, manifest.Bytes)
			return
		}
	case wirePrefix + "/block":
		if !validDigest(input.Digest) {
			http.Error(writer, "invalid block digest", http.StatusBadRequest)
			return
		}
		if node.handlers.Block == nil {
			break
		}
		var data []byte
		data, err = node.handlers.Block(ctx, peer, input.Session, input.Digest)
		if err == nil && (len(data) == 0 || len(data) > MaxBlockBytes || sha(data) != input.Digest) {
			err = ErrIntegrity
		}
		if err == nil {
			writeBytes(writer, data)
			return
		}
	case wirePrefix + "/progress", wirePrefix + "/receipt":
		if len(input.Payload) > MaxEventBytes {
			http.Error(writer, "event too large", http.StatusBadRequest)
			return
		}
		callback := node.handlers.Progress
		if path == wirePrefix+"/receipt" {
			callback = node.handlers.Receipt
		}
		if callback == nil {
			break
		}
		err = callback(ctx, peer, input.Session, input.Payload)
		if err == nil {
			writer.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if err == nil {
		err = ErrNotFound
	}
	writeError(writer, err)
}

func (node *Node) jsonCall(ctx context.Context, peer Peer, path string, request wireRequest, result any) error {
	return node.post(ctx, peer, path, request, func(response *http.Response) error {
		return readJSON(response.Body, 1024, result)
	})
}

func (node *Node) post(ctx context.Context, peer Peer, path string, request wireRequest, read func(*http.Response) error) error {
	if !node.validPeer(peer) || !validSession(request.Session) {
		return fmt.Errorf("distnet: invalid peer or session")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	return node.exchange(ctx, peer, http.MethodPost, path, body, read)
}

func (node *Node) exchange(ctx context.Context, peer Peer, method, path string, body []byte, read func(*http.Response) error) error {
	addr, err := netip.ParseAddrPort(peer.Address)
	if err != nil || addr.Port() == 0 || !node.onLink(addr.Addr()) || addr.String() != peer.Address {
		return fmt.Errorf("distnet: expected a literal on-link IPv4 endpoint")
	}
	ctx, cancel := context.WithTimeout(ctx, node.timeout)
	defer cancel()
	stop := context.AfterFunc(node.ctx, cancel)
	defer stop()
	if node.ctx.Err() != nil {
		return node.ctx.Err()
	}
	select {
	case node.outbound <- struct{}{}:
		defer func() { <-node.outbound }()
	case <-ctx.Done():
		return ctx.Err()
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://"+peer.Address+wirePrefix+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: node.bind.AsSlice()}}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network string, address string) (net.Conn, error) {
			for _, delay := range []time.Duration{25 * time.Millisecond, 75 * time.Millisecond, 175 * time.Millisecond, 375 * time.Millisecond, 0} {
				conn, err := dialer.DialContext(ctx, network, address)
				if !errors.Is(err, connectionRefused) || delay == 0 {
					return conn, err
				}
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				case <-timer.C:
				}
			}
			return nil, ErrBusy
		},
		DisableKeepAlives: true, DisableCompression: true,
		MaxResponseHeaderBytes: 8 << 10,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{node.cert}, InsecureSkipVerify: true,
			VerifyConnection: func(state tls.ConnectionState) error {
				pin, err := identityPin(state)
				if err != nil || (peer.Pin != "" && pin != peer.Pin) {
					return ErrIntegrity
				}
				return nil
			},
		},
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		if read != nil {
			return read(response)
		}
	case http.StatusNoContent:
		if read == nil {
			return nil
		}
	case http.StatusForbidden:
		return ErrUnauthorized
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusUnprocessableEntity:
		return ErrIntegrity
	case http.StatusServiceUnavailable:
		return ErrBusy
	case http.StatusGatewayTimeout:
		return context.DeadlineExceeded
	}
	return fmt.Errorf("distnet: unexpected response status %d", response.StatusCode)
}

func readBounded(reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, ErrIntegrity
	}
	return data, nil
}

func readJSON(reader io.Reader, limit int, result any) error {
	data, err := readBounded(reader, limit)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, result); err != nil {
		return ErrIntegrity
	}
	return nil
}

func writeJSON(writer http.ResponseWriter, message any) {
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(message)
}

func writeBytes(writer http.ResponseWriter, parts ...[]byte) {
	length := 0
	for _, part := range parts {
		length += len(part)
	}
	writer.Header().Set("Content-Type", "application/octet-stream")
	writer.Header().Set("Content-Length", strconv.Itoa(length))
	for _, part := range parts {
		if _, err := writer.Write(part); err != nil {
			return
		}
	}
}

func writeError(writer http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrUnauthorized):
		status = http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrIntegrity):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, ErrBusy):
		status = http.StatusServiceUnavailable
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	}
	http.Error(writer, http.StatusText(status), status)
}

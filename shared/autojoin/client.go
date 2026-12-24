package autojoin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode"
)

var errPin = errors.New("autojoin: invalid or mismatched certificate fingerprint")
var errJoin = errors.New("autojoin: enrollment failed")

func validPin(pin string) bool {
	return len(pin) == sha256.Size*2 && strings.Trim(pin, "0123456789abcdef") == "" && strings.Trim(pin, "0") != ""
}

func pinnedTLS(pin string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true, VerifyConnection: func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errPin
		}
		digest := sha256.Sum256(state.PeerCertificates[0].Raw)
		if hex.EncodeToString(digest[:]) != pin {
			return errPin
		}
		return nil
	}}
}

type secureTransport struct{ *http.Transport }

func (transport secureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ip, err := netip.ParseAddr(req.URL.Hostname())
	if req.URL.Scheme != "https" || req.URL.User != nil || err != nil || !ip.Is4() || !(ip.IsPrivate() || ip.IsLoopback()) {
		return nil, errJoin
	}
	return transport.Transport.RoundTrip(req)
}

func Client(pin string) (*http.Client, error) {
	if !validPin(pin) {
		return nil, errPin
	}
	return newClient(pin, &net.Dialer{Timeout: 4 * time.Second}), nil
}

func newClient(pin string, dialer *net.Dialer) *http.Client {
	transport := &http.Transport{TLSClientConfig: pinnedTLS(pin), DialContext: dialer.DialContext, TLSHandshakeTimeout: 4 * time.Second, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10}
	return &http.Client{Transport: secureTransport{transport}, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func Join(ctx context.Context, req Request, pin string) (Binding, error) {
	if err := ctx.Err(); err != nil {
		return Binding{}, err
	}
	if (req.Ticket != "" || pin != "") && !validPin(pin) {
		return Binding{}, errPin
	}
	if !validPin(req.Secret) {
		return Binding{}, errJoin
	}
	manager, err := discover(ctx, pin)
	if err != nil {
		return Binding{}, err
	}
	client := newClient(manager.pin, manager.dialer())
	defer client.CloseIdleConnections()
	return postJoin(ctx, client, manager.url(), manager.pin, req)
}

func scopedSecret(secret, pin string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(pin))
	return hex.EncodeToString(mac.Sum(nil))
}

func postJoin(ctx context.Context, client *http.Client, endpoint, pin string, input Request) (Binding, error) {
	input.Secret = scopedSecret(input.Secret, pin)
	data, err := json.Marshal(input)
	if err != nil {
		return Binding{}, errJoin
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/api/agent/join", bytes.NewReader(data))
	if err != nil {
		return Binding{}, errJoin
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return Binding{}, ctx.Err()
		}
		return Binding{}, errJoin
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusAccepted:
		return Binding{}, ErrPending
	case http.StatusOK:
	default:
		return Binding{}, errJoin
	}
	var result Binding
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil || result.TerminalID <= 0 || result.Token == "" || len(result.Token) > 4096 || strings.ContainsFunc(result.Token, func(char rune) bool { return unicode.IsSpace(char) || unicode.IsControl(char) }) {
		return Binding{}, errJoin
	}
	result.URL, result.Pin = endpoint, pin
	return result, nil
}

func Find(ctx context.Context, pin string) (string, error) {
	if !validPin(pin) {
		return "", errPin
	}
	manager, err := discover(ctx, pin)
	if err != nil {
		return "", err
	}
	return manager.url(), nil
}

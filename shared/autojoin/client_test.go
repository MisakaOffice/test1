package autojoin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPinnedLeafAndNoRedirectOrPlaintext(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		if request.URL.Path == "/redirect" {
			http.Redirect(writer, request, "/other", 307)
		}
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	pin := fmt.Sprintf("%x", sha256.Sum256(server.Certificate().Raw))
	for _, bad := range []string{"", strings.ToUpper(pin), pin + "00", strings.Repeat("z", 64), strings.Repeat("0", 64)} {
		if _, err := Client(bad); err == nil {
			t.Error("invalid pin accepted")
		}
	}
	wrong, err := Client(fmt.Sprintf("%x", sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)))
	if err != nil {
		t.Fatal(err)
	}
	defer wrong.CloseIdleConnections()
	if _, err = wrong.Post(server.URL, "application/json", strings.NewReader("secret")); err == nil || hits.Load() != 0 {
		t.Fatal("SPKI accepted instead of raw leaf")
	}
	client, err := Client(pin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	resp, err := client.Get(server.URL + "/redirect")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 307 || hits.Load() != 1 {
		t.Fatal("followed redirect")
	}
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer plain.Close()
	if _, err = client.Get(plain.URL); err == nil || hits.Load() != 1 {
		t.Fatal("plaintext request sent")
	}
}

func TestJoinBindingAndSanitizedErrors(t *testing.T) {
	input := Request{Secret: NewSecret(), Name: "测试机", MAC: "02:11:22:33:44:55", OS: "cloudos", InstanceID: "cloudos", Ticket: "one-time"}
	for _, item := range []struct {
		code    int
		body    string
		success bool
	}{
		{200, `{"terminal_id":12,"terminal_token":"issued"}`, true},
		{202, "secret", false},
		{403, "one-time", false},
		{200, `{"terminal_id":0,"terminal_token":"issued"}`, false},
		{200, `{"terminal_id":12,"terminal_token":"bad\nheader"}`, false},
		{200, `{"terminal_id":12,"terminal_token":"issued"} {}`, false},
		{200, strings.Repeat("a", 65537), false},
	} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			var body Request
			if request.Method != "POST" || request.URL.RequestURI() != "/api/agent/join" || request.Header.Get("Content-Type") != "application/json" || request.Header.Get("Authorization") != "" || json.NewDecoder(request.Body).Decode(&body) != nil || body.Secret == input.Secret || body.Secret == "" {
				t.Error("invalid join request")
			}
			body.Secret = input.Secret
			if body != input {
				t.Error("join fields changed")
			}
			writer.WriteHeader(item.code)
			_, _ = io.WriteString(writer, item.body)
		}))
		pin := fmt.Sprintf("%x", sha256.Sum256(server.Certificate().Raw))
		client, err := Client(pin)
		if err != nil {
			t.Fatal(err)
		}
		binding, err := postJoin(t.Context(), client, server.URL, pin, input)
		client.CloseIdleConnections()
		server.Close()
		switch {
		case item.code == 202:
			if !errors.Is(err, ErrPending) || binding != (Binding{}) {
				t.Fatal("pending response not recognized")
			}
		case item.success:
			if err != nil || binding != (Binding{URL: server.URL, Pin: pin, TerminalID: 12, Token: "issued"}) {
				t.Fatal("invalid binding", err)
			}
		default:
			if err == nil || binding != (Binding{}) || strings.Contains(err.Error(), "one-time") || strings.Contains(err.Error(), input.Secret) || strings.Contains(err.Error(), "issued") {
				t.Fatal("leaked or accepted invalid response")
			}
		}
	}
}

func TestJoinCancellationAndInvalidPins(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Join(ctx, Request{}, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Join(t.Context(), Request{}, "bad"); err == nil {
		t.Fatal("bad pin")
	}
	if err := Serve(t.Context(), "bad"); err == nil {
		t.Fatal("served invalid pin")
	}
	if _, err := Join(t.Context(), Request{Secret: NewSecret(), Ticket: "private"}, ""); !errors.Is(err, errPin) {
		t.Fatal("ticket requires provisioned pin", err)
	}
}

func TestEnrollmentSecretIsManagerScoped(t *testing.T) {
	secret := NewSecret()
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(first))
	derived := scopedSecret(secret, first)
	if derived != fmt.Sprintf("%x", mac.Sum(nil)) || derived == secret || derived == scopedSecret(secret, second) || derived != scopedSecret(secret, first) {
		t.Fatal("secret not stable and manager-specific")
	}
}

func TestInterfaceBoundTLSOnLoopback(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) { writer.WriteHeader(204) }))
	defer server.Close()
	pin := fmt.Sprintf("%x", sha256.Sum256(server.Certificate().Raw))
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}
		manager := candidate{link: link{iface.Index, netip.MustParsePrefix("127.0.0.1/8")}, pin: pin}
		client := newClient(pin, manager.dialer())
		defer client.CloseIdleConnections()
		response, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 204 {
			t.Fatal(response.StatusCode)
		}
		return
	}
	t.Skip("no IPv4 loopback")
}

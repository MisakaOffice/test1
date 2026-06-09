package agent

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientNormalizesServerURLAndRegistersTerminal(t *testing.T) {
	var sawPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"terminal_id":7,"terminal_token":"token-7"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL + "/")
	result, err := client.Register(RegisterRequest{
		Name:      "pc-01",
		MAC:       "00:11:22:33:44:55",
		IP:        "192.168.1.21",
		Hostname:  "pc-01",
		BootMode:  "UEFI",
		AgentMode: "guest",
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if sawPath != "/api/agent/register" {
		t.Fatalf("unexpected path: %s", sawPath)
	}
	if result.TerminalID != 7 || result.Token != "token-7" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

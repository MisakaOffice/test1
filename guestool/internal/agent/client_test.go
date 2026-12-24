package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientNeverForwardsCredentialsOrAcceptsOversizedResponses(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		t.Error("followed credential-bearing redirect")
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api/agent/tasks" {
			writer.Write([]byte(`[{"id":1,"type":"` + strings.Repeat("x", 2<<20) + `"}]`))
			return
		}
		http.Redirect(writer, request, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client := NewClient(server.URL)
	client.SetToken("credential")
	if err := client.Heartbeat(t.Context(), HeartbeatRequest{}); err == nil {
		t.Error("accepted redirect")
	}
	if _, err := client.Tasks(t.Context()); err == nil {
		t.Error("accepted oversized task batch")
	}
}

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
	result, err := client.Register(t.Context(), RegisterRequest{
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

func TestClientRejectsIncompleteRegistration(t *testing.T) {
	for _, body := range []string{`{"terminal_id":7}`, `{"terminal_token":"token"}`, `{"terminal_id":7,"terminal_token":" "}`} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Write([]byte(body))
		}))
		client := NewClient(server.URL)
		_, err := client.Register(t.Context(), RegisterRequest{AgentMode: "guest"})
		server.Close()
		if err == nil || client.token != "" {
			t.Error("accepted incomplete registration")
		}
	}
}

func TestClientReportsExplicitFailureWithoutCloudOSHandoff(t *testing.T) {
	var requests []TaskProgressRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/tasks/19/progress" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("unexpected progress request %s %s", r.Method, r.URL.Path)
		}
		var input TaskProgressRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("decode progress: %v", err)
			return
		}
		requests = append(requests, input)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	client.SetToken("token")
	task := Task{ID: 19, Type: "restore_snapshot", PayloadJSON: `{"snapshot_id":"snap-001","target_disk":{"path":"/dev/sdb"}}`}
	want := FailureProgress(task.Type, "UNSUPPORTED_TASK", "no offline executor")
	if err := client.ReportProgress(t.Context(), task.ID, want); err != nil {
		t.Fatalf("report failure: %v", err)
	}
	if len(requests) != 1 || requests[0] != want || want.Status != "failed" || want.Progress != 0 || want.ErrorMessage == "" {
		t.Fatalf("unexpected reported progress: %+v", requests)
	}
}

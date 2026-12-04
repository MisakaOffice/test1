package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigRequiresServerAndStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloudos-agent.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"","cache_dir":"","log_dir":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("LoadConfig() error = nil, want validation error")
	}
}

func TestLoadConfigAppliesSafeDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloudos-agent.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"http://127.0.0.1:8080","terminal_token":"token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.PollInterval <= 0 || config.CacheDir == "" || config.LogDir == "" {
		t.Fatalf("unsafe defaults: %+v", config)
	}
}

func TestServiceHeartbeatAndTaskPollingUseGoClient(t *testing.T) {
	var heartbeatSeen, tasksSeen bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/heartbeat":
			heartbeatSeen = true
			w.WriteHeader(http.StatusOK)
		case "/api/agent/tasks":
			tasksSeen = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	service := NewService(Config{ServerURL: server.URL, TerminalToken: "token", PollInterval: 1})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.runCycle(ctx); err != nil {
		t.Fatal(err)
	}
	if !heartbeatSeen || !tasksSeen {
		t.Fatalf("cycle did not call heartbeat and tasks: heartbeat=%v tasks=%v", heartbeatSeen, tasksSeen)
	}
}

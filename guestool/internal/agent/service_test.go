package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func testConfig(t *testing.T, fields map[string]any) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.json")
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestRejectUnsafeServerURLs(t *testing.T) {
	for _, raw := range []string{"http://management.example.org", "http://localhost.example", "https://user:secret@host", "https://host?key=secret", "https://host#secret", "file:///path", "https://"} {
		path := filepath.Join(t.TempDir(), "agent.json")
		data, _ := json.Marshal(map[string]string{"server_url": raw})
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil || strings.Contains(err.Error(), "secret") {
			t.Error("accepted unsafe URL or exposed credentials")
		}
	}
}

func TestNoRegistrationByMACAlone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		t.Error("sent request without an enrollment secret")
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, MAC: "02:00:00:00:00:01"})
	if err := service.runCycle(t.Context()); err == nil {
		t.Fatal("no enrollment secret required")
	}
}

func TestEnrollmentNeedsWritableCredentialStorageBeforeRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		t.Error("enrolled without durable credential storage")
	}))
	defer server.Close()
	config := testConfig(t, map[string]any{"server_url": server.URL, "enrollment_token": "bootstrap", "mac": "02:00:00:00:00:01"})
	config.path = filepath.Join(t.TempDir(), "missing", "agent.json")
	if err := NewService(config).runCycle(t.Context()); err == nil {
		t.Fatal("missing credential directory accepted")
	}
}

func TestEnrollmentSurvivesRestartAndRetiresBootstrapSecret(t *testing.T) {
	var registrations int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/agent/register":
			registrations++
			var input map[string]any
			if json.NewDecoder(request.Body).Decode(&input) != nil || input["enrollment_token"] != "bootstrap" || request.Header.Get("Authorization") != "" {
				t.Error("bad enrollment credentials")
			}
			fmt.Fprint(writer, `{"terminal_id":7,"terminal_token":"issued"}`)
		case "/api/agent/heartbeat", "/api/agent/tasks":
			if request.Header.Get("Authorization") != "Bearer issued" {
				t.Error("missing terminal credential")
			}
			if request.Method == http.MethodGet {
				fmt.Fprint(writer, "[]")
			}
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "agent.json")
	data := fmt.Sprintf(`{"server_url":%q,"enrollment_token":"bootstrap","mac":"02:00:00:00:00:01"}`, server.URL)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		config, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := NewService(config).runCycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := LoadConfig(path)
	raw, readErr := os.ReadFile(path)
	if err != nil || readErr != nil || registrations != 1 || stored.TerminalID != 7 || stored.TerminalToken != "issued" || strings.Contains(string(raw), "bootstrap") {
		t.Fatal("enrollment did not replace bootstrap credentials on disk")
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatal("insecure config permissions")
	}
}

func TestLoadConfigRequiresServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guestool.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"","cache_dir":"","log_dir":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("LoadConfig() error = nil, want validation error")
	}
}

func TestLoadConfigAppliesSafeDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guestool.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"http://127.0.0.1:8080","terminal_token":"token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.PollInterval <= 0 || config.AgentMode != "guest" {
		t.Fatal("expected guest mode and positive polling interval")
	}
}

func TestConfigPath(t *testing.T) {
	t.Setenv("CONFIG_PATH", "")
	want := "/etc/guestool/agent.json"
	if runtime.GOOS == "windows" {
		t.Setenv("ProgramData", `D:\ProgramData`)
		want = `D:\ProgramData\TCI\Guestool\agent.json`
	}
	if got := ConfigPath(); got != want {
		t.Fatalf("default path = %q, want %q", got, want)
	}
	t.Setenv("CONFIG_PATH", "explicit.json")
	if ConfigPath() != "explicit.json" {
		t.Fatal("ignored CONFIG_PATH")
	}
}

func TestLoadConfigRejectsCloudOSMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"http://localhost","agent_mode":"cloudos"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("accepted CloudOS configuration")
	}
}

func TestServiceRetriesRejectedReceiptBeforeClaimingMoreTasks(t *testing.T) {
	var attempts, polls int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/agent/heartbeat":
		case "/api/agent/tasks":
			polls++
			if polls == 1 {
				fmt.Fprint(writer, `[{"id":12,"type":"shutdown"}]`)
				return
			}
			if attempts != 2 {
				t.Error("claimed another batch before retrying failed receipt")
			}
			fmt.Fprint(writer, `[]`)
		case "/api/agent/tasks/12/progress":
			attempts++
			if attempts == 1 {
				writer.WriteHeader(http.StatusServiceUnavailable)
			}
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, TerminalToken: "token"})
	if err := service.runCycle(t.Context()); err == nil {
		t.Error("lost report failure")
	}
	if err := service.runCycle(t.Context()); err != nil || attempts != 2 || polls != 2 {
		t.Fatalf("attempts=%d polls=%d error=%v", attempts, polls, err)
	}
}

func TestServiceRegistersOnceAndUsesGuestIdentity(t *testing.T) {
	var registrations, heartbeats, polls int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/agent/register" && request.Header.Get("Authorization") != "Bearer issued" {
			t.Error("missing registered token")
		}
		switch request.URL.Path {
		case "/api/agent/register":
			registrations++
			var input RegisterRequest
			if err := json.NewDecoder(request.Body).Decode(&input); err != nil || input.AgentMode != "guest" || input.MAC != "02:00:00:00:00:01" || input.Hostname != "pc-01" || input.Name != "desk" {
				t.Errorf("invalid registration: %+v, %v", input, err)
			}
			fmt.Fprint(writer, `{"terminal_id":7,"terminal_token":"issued"}`)
		case "/api/agent/heartbeat":
			heartbeats++
			var input HeartbeatRequest
			if err := json.NewDecoder(request.Body).Decode(&input); err != nil || input.Status != "online_guest" || input.CurrentSystem != runtime.GOOS {
				t.Errorf("invalid heartbeat: %+v, %v", input, err)
			}
		case "/api/agent/tasks":
			polls++
			fmt.Fprint(writer, "[]")
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	service := NewService(testConfig(t, map[string]any{"server_url": server.URL, "mac": "02:00:00:00:00:01", "name": "desk", "hostname": "pc-01", "enrollment_token": "bootstrap"}))
	for range 2 {
		if err := service.runCycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if registrations != 1 || heartbeats != 2 || polls != 2 {
		t.Fatalf("register=%d heartbeat=%d tasks=%d", registrations, heartbeats, polls)
	}
}

func TestRegistrationFailureStopsCycleAndRetries(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.URL.Path)
		switch request.URL.Path {
		case "/api/agent/register":
			if len(requests) == 1 {
				fmt.Fprint(writer, `{"terminal_id":7}`)
				return
			}
			fmt.Fprint(writer, `{"terminal_id":7,"terminal_token":"issued"}`)
		case "/api/agent/heartbeat":
			writer.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected poll after failed authentication: %s", request.URL.Path)
		}
	}))
	defer server.Close()
	service := NewService(testConfig(t, map[string]any{"server_url": server.URL, "mac": "02:00:00:00:00:01", "enrollment_token": "bootstrap"}))
	for range 3 {
		if err := service.runCycle(t.Context()); err == nil {
			t.Fatal("expected registration or heartbeat failure")
		}
	}
	if !slices.Equal(requests, []string{"/api/agent/register", "/api/agent/register", "/api/agent/heartbeat", "/api/agent/heartbeat"}) {
		t.Fatalf("unexpected sequence: %v", requests)
	}
}

func TestGuestHeartbeatBothPlatforms(t *testing.T) {
	for _, system := range []string{"windows", "linux"} {
		t.Run(system, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				var input HeartbeatRequest
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil || input.Status != "online_guest" || input.CurrentSystem != system || input.IP != "192.0.2.1" {
					t.Errorf("unexpected heartbeat: %+v, %v", input, err)
				}
			}))
			defer server.Close()
			if err := NewClient(server.URL).Heartbeat(t.Context(), guestHeartbeat(system, "192.0.2.1")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGuestWaitNegotiation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api/agent/heartbeat" {
			fmt.Fprint(writer, `{"terminal_id":1,"task_wait":true}`)
			return
		}
		if request.URL.Query().Get("wait") != "1" || request.URL.Query().Get("boot_id") == "" {
			t.Error("missing long poll negotiation")
		}
		fmt.Fprint(writer, `[]`)
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, TerminalToken: "configured"})
	if err := service.runCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestStopCancelsInFlightHeartbeat(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/agent/heartbeat" {
			t.Errorf("unexpected request: %s", request.URL.Path)
			return
		}
		close(started)
		<-release
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Config{ServerURL: server.URL, TerminalToken: "configured"}) }()
	select {
	case <-started:
		cancel()
	case <-ctx.Done():
		t.Fatal("agent did not start")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("stop did not interrupt heartbeat")
	}
}

func TestRejectedTasksDoNotInterpretOfflineDiskFields(t *testing.T) {
	for _, test := range []struct{ payload, code string }{
		{`{"target_disk":["opaque"],"snapshot_id":42}`, "UNSUPPORTED_TASK"},
		{`{"target_disk":{"size":"not relevant"}}`, "UNSUPPORTED_TASK"},
		{`{`, "INVALID_TASK_PAYLOAD"},
		{`[]`, "INVALID_TASK_PAYLOAD"},
	} {
		result := rejectTask(Task{Type: "restore_snapshot", PayloadJSON: test.payload})
		if result.ErrorCode != test.code || result.Status != "failed" || result.Progress != 0 {
			t.Errorf("payload %s: got %+v", test.payload, result)
		}
	}
}

func TestServiceOnlyReportsFailuresForUnexecutedTasks(t *testing.T) {
	type serverTask struct {
		Task
		TargetID int64 `json:"target_id"`
	}
	tasks := []serverTask{}
	for index, kind := range []string{"unknown", "reboot", "shutdown", "enter_cloudos", "collect_logs", "install_cloudos", "register_terminal", "capture_image", "predownload_image", "create_snapshot", "restore_snapshot", "restore_system", "apply_system_template"} {
		tasks = append(tasks, serverTask{Task: Task{ID: int64(index + 1), Type: kind, PayloadJSON: `{}`}, TargetID: 99})
	}
	tasks = append(tasks, serverTask{Task: Task{ID: 42, Type: "restore_system", PayloadJSON: `{`}, TargetID: 99})
	reports := make(map[string][]TaskProgressRequest)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer configured" {
			t.Error("expected configured token without registration")
		}
		switch request.URL.Path {
		case "/api/agent/heartbeat":
		case "/api/agent/tasks":
			json.NewEncoder(writer).Encode(tasks)
		default:
			var input TaskProgressRequest
			if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			reports[request.URL.Path] = append(reports[request.URL.Path], input)
		}
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, TerminalToken: "configured"})
	if err := service.runCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		got := reports[fmt.Sprintf("/api/agent/tasks/%d/progress", task.ID)]
		wantCode := "UNSUPPORTED_TASK"
		switch task.Type {
		case "reboot", "shutdown":
			wantCode = "POWER_DISABLED"
		case "collect_logs", "register_terminal":
			wantCode = "TASK_NOT_IMPLEMENTED"
		}
		if task.ID == 42 {
			wantCode = "INVALID_TASK_PAYLOAD"
		}
		if len(got) != 1 || got[0].Status != "failed" || got[0].Stage != "rejected" || got[0].ErrorCode != wantCode || got[0].ErrorMessage == "" || got[0].Progress != 0 {
			t.Errorf("%s: expected one explicit rejection, got %+v", task.Type, got)
		}
	}
	if len(reports) != len(tasks) {
		t.Errorf("unexpected requests: %+v", reports)
	}
}

func TestRunDoesNotCreateLegacyDirectories(t *testing.T) {
	root := t.TempDir()
	var config Config
	data, err := json.Marshal(map[string]string{"cache_dir": filepath.Join(root, "cache"), "log_dir": filepath.Join(root, "logs")})
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatal("invalid test config")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Run(ctx, config); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected storage: %v, %v", entries, err)
	}
}

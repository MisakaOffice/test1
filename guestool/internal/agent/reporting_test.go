package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestUnboundServiceDoesNotRegisterOrSendTelemetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("network access before enrollment") }))
	defer server.Close()
	service := NewService(testConfig(t, map[string]any{"server_url": server.URL}))
	if err := service.runCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	view := service.local.Status()
	if view.Terminal.Online || view.Terminal.ID != 0 || view.Terminal.Inventory.OS != runtime.GOOS {
		t.Fatal("invalid unbound status")
	}
}

func TestServiceReportsLiveTelemetryAndDeduplicatesTasks(t *testing.T) {
	var results []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/agent/heartbeat":
			var beat HeartbeatRequest
			if json.NewDecoder(request.Body).Decode(&beat) != nil || beat.Inventory.OS != runtime.GOOS || beat.Inventory.MemoryBytes == 0 || beat.Metrics.UptimeSeconds == 0 || beat.Inventory.IP != "192.0.2.3" || beat.Inventory.IP != beat.IP {
				t.Error("missing telemetry or IP override")
			}
			fmt.Fprint(writer, `{"terminal_id":7,"name":"desk-7","group":"lab"}`)
		case "/api/agent/tasks":
			fmt.Fprint(writer, `[{"id":1,"type":"shutdown","payload_json":"{}"},{"id":1,"type":"reboot","payload_json":"{}"},{"id":2,"type":"unknown"}]`)
		default:
			var result TaskProgressRequest
			if err := json.NewDecoder(request.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			results = append(results, result.ErrorCode)
		}
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, TerminalToken: "issued", IP: "192.0.2.3"})
	for range 2 {
		if err := service.runCycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if service.config.TerminalID != 7 || service.config.Name != "desk-7" || service.config.Group != "lab" || !slices.Equal(results, []string{"POWER_DISABLED", "UNSUPPORTED_TASK"}) {
		t.Fatalf("missing display sync or duplicate results: %v", results)
	}
}

func TestReceiptRetryPreservesConsentOrder(t *testing.T) {
	var statuses []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var result TaskProgressRequest
		json.NewDecoder(request.Body).Decode(&result)
		statuses = append(statuses, result.Status)
		if len(statuses) == 1 {
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, TerminalToken: "issued"})
	service.pending = []receipt{{1, TaskProgressRequest{Status: "opened"}}, {1, TaskProgressRequest{Status: "ended"}}}
	if service.flushReceipts(t.Context()) == nil || len(statuses) != 1 {
		t.Fatal("sent ended before opened acknowledged")
	}
	if service.flushReceipts(t.Context()) != nil || !slices.Equal(statuses, []string{"opened", "opened", "ended"}) {
		t.Fatal("receipt order lost")
	}
}

func TestServiceDeliversLocalTasksAndReportsConsentOnce(t *testing.T) {
	var statuses []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/agent/heartbeat":
			fmt.Fprint(writer, `{"terminal_id":7}`)
		case "/api/agent/tasks":
			json.NewEncoder(writer).Encode([]Task{
				{ID: 2, Type: "notify", PayloadJSON: `{"message":"notice"}`},
				{ID: 3, Type: "assist", PayloadJSON: `{}`},
				{ID: 4, Type: "shutdown", TerminalID: 8, PayloadJSON: `{}`},
			})
		default:
			var result TaskProgressRequest
			if err := json.NewDecoder(request.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			statuses = append(statuses, result.Status)
		}
	}))
	defer server.Close()
	service := NewService(Config{ServerURL: server.URL, TerminalToken: "issued"})
	if err := service.runCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := service.local.Status()
	if !status.Terminal.Online || status.Terminal.Inventory.OS != runtime.GOOS || len(status.Tasks) != 2 || !slices.Equal(statuses, []string{"success", "running"}) {
		t.Fatal("incorrect first delivery")
	}
	if service.local.Respond(3, "accept") != nil || service.local.Respond(3, "end") != nil {
		t.Fatal("consent decision rejected")
	}
	if err := service.runCycle(t.Context()); err != nil || !slices.Equal(statuses, []string{"success", "running", "opened", "ended"}) {
		t.Fatalf("unexpected reports: %v, %v", statuses, err)
	}
}

func TestPowerCannotRunWithoutTrustedEndpointAndCredentials(t *testing.T) {
	for _, config := range []Config{
		{ServerURL: "http://remote.example", TerminalToken: "issued", AllowPower: true},
		{ServerURL: "https://remote.example", AllowPower: true},
		{ServerURL: "https://remote.example", TerminalToken: "issued"},
	} {
		service := NewService(config)
		service.power = func(Task, bool) TaskProgressRequest { t.Fatal("unsafe dispatch"); return TaskProgressRequest{} }
		result, _ := service.dispatch(Task{ID: 1, Type: "cancel_shutdown", PayloadJSON: `{}`})
		if result.ErrorCode != "POWER_DISABLED" {
			t.Fatal("policy check skipped")
		}
	}
}

func TestSettingsCannotTransferIssuedIdentityOrPendingReceipts(t *testing.T) {
	config := testConfig(t, map[string]any{"server_url": "https://old.example", "terminal_token": "issued", "terminal_id": 7})
	service := NewService(config)
	service.pending = []receipt{{taskID: 1}}
	settings := fleet.Settings{ServerURL: "https://new.example"}
	if service.applySettings(fleet.Settings{ServerURL: config.ServerURL, EnrollmentToken: "duplicate"}) == nil {
		t.Fatal("same-server enrollment silently wiped the existing credential")
	}
	if service.applySettings(settings) == nil {
		t.Fatal("changing servers requires new enrollment")
	}
	settings.EnrollmentToken = "bootstrap"
	if err := service.applySettings(settings); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(config.path)
	if err != nil || loaded.TerminalToken != "" || loaded.TerminalID != 0 || loaded.EnrollmentToken != "bootstrap" || service.client.token != "" || len(service.pending) > 0 {
		t.Fatal("settings transferred identity or stale receipts")
	}
}

func TestInterruptedPowerTaskIsNotExecutedAfterRestart(t *testing.T) {
	config := testConfig(t, map[string]any{"server_url": "https://management.example", "terminal_token": "issued", "allow_power": true})
	service := NewService(config)
	var calls int
	execute := func(task Task, enabled bool) TaskProgressRequest {
		calls++
		if !enabled {
			t.Fatal("unexpected disabled policy")
		}
		stored, err := LoadConfig(config.path)
		if err != nil {
			t.Fatal(err)
		}
		restarted := NewService(stored)
		restarted.power = func(Task, bool) TaskProgressRequest {
			t.Fatal("repeated unconfirmed power action")
			return TaskProgressRequest{}
		}
		if result, _ := restarted.dispatch(task); result.Status != "failed" {
			t.Fatal("reported interrupted action as successful")
		}
		return TaskProgressRequest{Status: "scheduled", Stage: "scheduled"}
	}
	service.power = execute
	task := Task{ID: 41, Type: "shutdown", PayloadJSON: `{"delay_seconds":60}`}
	if result, _ := service.dispatch(task); result.Status != "scheduled" {
		t.Fatal("did not record scheduled result")
	}
	stored, err := LoadConfig(config.path)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewService(stored)
	restarted.power = execute
	if result, _ := restarted.dispatch(task); result.Status != "scheduled" || calls != 1 {
		t.Fatal("did not replay original receipt")
	}
}

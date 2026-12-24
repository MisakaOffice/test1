package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

type offlineTransport func(*http.Request) string

func (transport offlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(transport(request))), Request: request}, nil
}

type receiptTransport func(*http.Request) int

func (transport receiptTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: transport(request), Body: http.NoBody, Request: request}, nil
}

func TestExpiredReceiptsDoNotBlockPolling(test *testing.T) {
	service := offlineService(test)
	service.config.TerminalToken, service.config.EnrollmentToken, service.config.TerminalID = "issued", "", 7
	service.client.SetToken("issued")
	service.pending = []receipt{{taskID: 1}, {taskID: 2}, {taskID: 3}}
	var paths []string
	service.client.http.Transport = receiptTransport(func(request *http.Request) int {
		paths = append(paths, request.URL.Path)
		switch request.URL.Path {
		case "/api/agent/tasks/1/progress":
			return 404
		case "/api/agent/tasks/2/progress":
			return 409
		default:
			return 200
		}
	})
	err := service.runCycle(test.Context())
	if err != nil || len(service.pending) != 0 || !slices.Equal(paths, []string{"/api/agent/heartbeat", "/api/agent/tasks/1/progress", "/api/agent/tasks/2/progress", "/api/agent/tasks/3/progress", "/api/agent/tasks"}) {
		test.Fatal("stale receipt blocked the queue", paths, err)
	}
	for _, status := range []int{400, 401, 403, 429, 500, 503} {
		service.pending = []receipt{{taskID: 4}, {taskID: 5}}
		service.client.http.Transport = receiptTransport(func(*http.Request) int { return status })
		if service.flushReceipts(test.Context()) == nil || len(service.pending) != 2 || service.pending[0].taskID != 4 {
			test.Fatal("dropped retryable receipt", status)
		}
	}
}

func TestReturnRequiresConfirmedCloudOSDefault(test *testing.T) {
	for _, explicit := range []bool{false, true} {
		fields := map[string]any{
			"server_url": "https://management.example", "terminal_token": "issued", "terminal_id": 7,
			"instance_id": "lab-01", "mac": deviceMAC, "allow_power": true, "allow_return": true,
		}
		if explicit {
			fields["cloudos_default_boot_confirmed"] = false
		}
		service := NewService(testConfig(test, fields))
		service.inventory.MAC = deviceMAC
		service.power = func(Task, bool) TaskProgressRequest {
			test.Fatal("reboot attempted without local boot confirmation")
			return TaskProgressRequest{}
		}
		if service.canReturn() || slices.Contains(service.capabilities(), "enter_cloudos") {
			test.Errorf("advertised return without confirmation, explicit false: %v", explicit)
		}
		task := Task{ID: 17, TerminalID: 7, Type: "enter_cloudos", PayloadJSON: `{"delay_seconds":60}`}
		if result, _ := service.dispatch(task); result.Status != "failed" || len(service.config.PowerReceipts) != 0 {
			test.Fatal("unconfirmed return was scheduled or recorded")
		}
	}
}

func TestReturnDeliveryIsOnlyScheduled(test *testing.T) {
	service := offlineService(test)
	service.config.TerminalToken, service.config.EnrollmentToken, service.config.TerminalID = "issued", "", 7
	service.client.SetToken("issued")
	calls, reports := 0, 0
	service.power = func(action Task, enabled bool) TaskProgressRequest {
		if !enabled || action.Type != "reboot" {
			test.Fatal("wrong action")
		}
		calls++
		return TaskProgressRequest{Status: "scheduled", Stage: "scheduled"}
	}
	service.client.http.Transport = offlineTransport(func(request *http.Request) string {
		switch request.URL.Path {
		case "/api/agent/heartbeat":
			return `{"terminal_id":7}`
		case "/api/agent/tasks":
			return `[{"id":17,"terminal_id":7,"type":"enter_cloudos","payload_json":"{\"delay_seconds\":60}"}]`
		case "/api/agent/tasks/17/progress":
			var report TaskProgressRequest
			if json.NewDecoder(request.Body).Decode(&report) != nil || report.Status != "scheduled" || report.Progress != 0 {
				test.Fatal("premature return completion")
			}
			reports++
		default:
			test.Fatal("unexpected endpoint")
		}
		return ""
	})
	for range 2 {
		if err := service.runCycle(test.Context()); err != nil {
			test.Fatal(err)
		}
	}
	if calls != 1 || reports != 1 {
		test.Fatal("repeated return", calls, reports)
	}
}

const deviceMAC = "02:00:00:00:00:01"

func offlineService(test *testing.T) *Service {
	test.Helper()
	config := testConfig(test, map[string]any{
		"server_url": "https://management.example", "enrollment_token": "one-use-code", "instance_id": "lab-01",
		"allow_power": true, "allow_return": true, "mac": deviceMAC,
		"cloudos_default_boot_confirmed": true,
	})
	service := NewService(config)
	service.sample = func(context.Context, string, string) (fleet.Inventory, fleet.Metrics) {
		return fleet.Inventory{MAC: deviceMAC, Hostname: "desk", OS: runtime.GOOS}, fleet.Metrics{}
	}
	service.power = func(Task, bool) TaskProgressRequest {
		test.Fatal("unexpected power operation")
		return TaskProgressRequest{}
	}
	service.client.http.Transport = offlineTransport(func(*http.Request) string { test.Fatal("unexpected request"); return "" })
	return service
}

func TestStableBootIdentity(test *testing.T) {
	first, err := bootID()
	second, again := bootID()
	if err != nil || again != nil || len(first) != 36 || first != second || first == "00000000-0000-0000-0000-000000000000" {
		test.Fatal("missing or unstable boot identity", err, again)
	}
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil || first != strings.TrimSpace(string(data)) {
			test.Fatal("not the kernel boot ID")
		}
	}
}

func TestPairHeartbeatAndSessionBoundHandoff(test *testing.T) {
	service := offlineService(test)
	boot := "98832da4-de4e-4db4-95fc-e6b9ba34f0d5"
	service.readBootID = func() (string, error) { return boot, nil }
	var registrations, beats, polls int
	service.client.http.Transport = offlineTransport(func(request *http.Request) string {
		switch request.URL.Path {
		case "/api/agent/register":
			registrations++
			var data map[string]any
			if json.NewDecoder(request.Body).Decode(&data) != nil || data["enrollment_token"] != "one-use-code" || data["instance_id"] != "lab-01" || data["current_system"] != runtime.GOOS || request.Header.Get("Authorization") != "" {
				test.Fatal("bad pairing request")
			}
			return `{"terminal_id":7,"terminal_token":"issued"}`
		case "/api/agent/heartbeat":
			beats++
			var beat HeartbeatRequest
			if json.NewDecoder(request.Body).Decode(&beat) != nil || beat.InstanceID != "lab-01" || beat.CurrentSystem != runtime.GOOS || beat.BootID != boot || !slices.Equal(beat.Capabilities, []string{"notify", "assist", "shutdown", "reboot", "cancel_shutdown", "enter_cloudos"}) {
				test.Fatal("bad session heartbeat")
			}
			if (beats == 2 && beat.Handoff != "challenge") || (beats != 2 && beat.Handoff != "") {
				test.Fatal("wrong handoff scope")
			}
			if beats == 2 {
				return `{"terminal_id":7}`
			}
			return `{"terminal_id":7,"handoff":"challenge"}`
		case "/api/agent/tasks":
			polls++
			if request.Method != "GET" || request.URL.Query().Get("boot_id") != boot || request.Header.Get("Authorization") != "Bearer issued" {
				test.Fatal("unscoped poll")
			}
			return `[]`
		default:
			test.Fatal("unexpected request")
		}
		return ""
	})
	for cycle := range 4 {
		if cycle == 3 {
			boot = "2742618a-dc47-4130-b1b7-6b2b75905210"
		}
		if err := service.runCycle(test.Context()); err != nil {
			test.Fatal(err)
		}
	}
	if registrations != 1 || beats != 4 || polls != 4 {
		test.Fatal(registrations, beats, polls)
	}
	stored, err := os.ReadFile(service.config.path)
	if err != nil || strings.Contains(string(stored), "challenge") || strings.Contains(string(stored), "one-use-code") {
		test.Fatal("persisted transient credentials")
	}
	if err := service.applySettings(fleet.Settings{ServerURL: "https://other.example", EnrollmentToken: "new-code"}); err != nil {
		test.Fatal(err)
	}
	reloaded, err := LoadConfig(service.config.path)
	if err != nil || service.handoff != "" || service.config.AllowReturn || service.config.CloudOSDefaultBootConfirmed || reloaded.CloudOSDefaultBootConfirmed {
		test.Fatal("binding change retained previous authorization")
	}
}

func TestCloneRejectedBeforeContact(test *testing.T) {
	service := offlineService(test)
	service.config.TerminalToken, service.config.EnrollmentToken, service.config.TerminalID = "issued", "", 7
	service.client.SetToken("issued")
	service.sample = func(_ context.Context, endpoint, preferred string) (fleet.Inventory, fleet.Metrics) {
		if endpoint != "" || preferred != deviceMAC {
			test.Fatal("route lookup before device check")
		}
		return fleet.Inventory{MAC: "02:00:00:00:00:02"}, fleet.Metrics{}
	}
	if err := service.runCycle(test.Context()); err == nil {
		test.Fatal("cloned credentials accepted")
	}
}

func TestInvalidSessionCannotPoll(test *testing.T) {
	for _, id := range []string{"legacy", "LEGACY", "cloudos", "..", "inst/other", ""} {
		if validInstance(id) {
			test.Fatal("invalid guest instance", id)
		}
	}
	service := offlineService(test)
	service.readBootID = func() (string, error) { return "", os.ErrNotExist }
	service.handoff = "previous"
	if err := service.runCycle(test.Context()); err == nil || service.handoff != "" {
		test.Fatal("retained stale handoff")
	}
	service.readBootID = bootID
	service.config.TerminalToken, service.config.EnrollmentToken, service.config.TerminalID = "issued", "", 7
	service.client.SetToken("issued")
	service.client.http.Transport = offlineTransport(func(request *http.Request) string {
		if request.URL.Path != "/api/agent/heartbeat" {
			test.Fatal("polled with invalid challenge")
		}
		return `{"terminal_id":7,"handoff":"` + strings.Repeat("x", 65) + `"}`
	})
	if err := service.runCycle(test.Context()); err == nil || service.handoff != "" {
		test.Fatal("accepted oversized challenge")
	}
}

func TestPowerPayloadIsClosed(test *testing.T) {
	for _, field := range []string{"instance_id", "mode", "alias", "revision", "message", "delay_seconds"} {
		for _, kind := range []string{"reboot", "shutdown", "enter_cloudos", "cancel_shutdown"} {
			payload := `{"delay_seconds":60,"` + field + `":null}`
			if kind == "cancel_shutdown" {
				payload = strings.Replace(payload, ":60", ":0", 1)
			}
			if _, err := powerDelay(Task{Type: kind, PayloadJSON: payload}); err == nil {
				test.Fatalf("%s accepted %s", kind, field)
			}
		}
	}
	for _, payload := range []string{`{}`, `null`, `{"delay_seconds":120}`, `{"delay_seconds":60} {}`, `{"delay_seconds":60,"delay_seconds":60}`} {
		if _, err := powerDelay(Task{Type: "enter_cloudos", PayloadJSON: payload}); err == nil {
			test.Fatal(payload)
		}
	}
}

func TestReturnPolicyAndDurableReplay(test *testing.T) {
	service := offlineService(test)
	service.config.TerminalToken, service.config.EnrollmentToken, service.config.TerminalID = "issued", "", 7
	service.client.SetToken("issued")
	service.inventory.MAC = deviceMAC
	task := Task{ID: 17, TerminalID: 7, Type: "enter_cloudos", PayloadJSON: `{"delay_seconds":60}`}
	for _, target := range []int64{0, 8} {
		wrong := task
		wrong.TerminalID = target
		if result, _ := service.dispatch(wrong); result.Status != "failed" {
			test.Fatal("unverified return target")
		}
	}
	for _, disable := range []func(*Config){
		func(config *Config) { config.AllowReturn = false }, func(config *Config) { config.AllowPower = false },
		func(config *Config) { config.InstanceID = "" }, func(config *Config) { config.TerminalID = 0 },
		func(config *Config) { config.MAC = "02:00:00:00:00:02" }, func(config *Config) { config.TerminalToken = "" },
	} {
		original := service.config
		disable(&service.config)
		if slices.Contains(service.capabilities(), "enter_cloudos") {
			test.Fatal("advertised unavailable return")
		}
		if result, _ := service.dispatch(task); result.Status != "failed" {
			test.Fatal("uncontrolled return")
		}
		service.config = original
	}
	service.config.AllowPower = false
	if !slices.Equal(service.capabilities(), []string{"notify", "assist"}) {
		test.Fatal("power policy ignored")
	}
	service.config.AllowPower = true
	calls := 0
	service.power = func(action Task, enabled bool) TaskProgressRequest {
		calls++
		if action.Type != "reboot" || action.ID != 17 || !enabled {
			test.Fatal("not a controlled reboot")
		}
		return TaskProgressRequest{Status: "scheduled", Stage: "scheduled"}
	}
	if result, _ := service.dispatch(task); result.Status != "scheduled" || calls != 1 {
		test.Fatal(result)
	}
	stored, err := LoadConfig(service.config.path)
	if err != nil {
		test.Fatal(err)
	}
	restarted := NewService(stored)
	restarted.power = service.power
	if result, _ := restarted.dispatch(task); result.Status != "scheduled" || calls != 1 {
		test.Fatal("return repeated or lost")
	}
}

package cloudfleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

const testBootID = "f57368ab-d99c-4806-a95c-67c8115be941"

type fleetTransport func(*http.Request) (*http.Response, error)

func (send fleetTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return send(request)
}

func fleetReply(status int, text string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(text)), Header: make(http.Header)}, nil
}

func testService(t *testing.T) *service {
	t.Helper()
	cfg, err := parseConfig([]byte(configJSON))
	if err != nil {
		t.Fatal(err)
	}
	return &service{cfg: cfg, bootID: testBootID, machineID: "local-id", client: newClient(),
		lanStatus: func(context.Context) (string, error) { return lanIdleSummary, nil },
		inventory: func(context.Context) ([]fleet.System, error) {
			return []fleet.System{{ID: "win01", Name: "实验", OS: "windows", Alias: "old", Mode: "restore", Revision: "V1"}}, nil
		},
		measure: func() (fleet.Inventory, fleet.Metrics) {
			return fleet.Inventory{Hostname: "test-host", MAC: cfg.MAC, OS: "cloudos"}, fleet.Metrics{UptimeSeconds: 50}
		},
		persist: func(credentials) error { return nil },
		power:   func(context.Context, string, int) error { t.Fatal("unexpected power action"); return nil },
		boot:    func(context.Context, fleet.Payload) error { t.Fatal("unexpected boot"); return nil },
	}
}

func TestFleetProtocolAndPendingAfterRestart(t *testing.T) {
	agent := testService(t)
	agent.cfg.AllowPower = true
	var disk []byte
	agent.persist = func(state credentials) error { var err error; disk, err = json.Marshal(state); return err }
	actions, reports, registers := 0, 0, 0
	agent.power = func(_ context.Context, kind string, delay int) error {
		stored, err := parseState(disk, agent.cfg, agent.machineID)
		if err != nil || stored.Last != 25 || kind != "reboot" || delay != 120 {
			t.Fatal("action before durable claim", err)
		}
		actions++
		return nil
	}
	agent.client.Transport = fleetTransport(func(request *http.Request) (*http.Response, error) {
		path := request.URL.RequestURI()
		if path != "/api/agent/register" && request.Header.Get("Authorization") != "Bearer local-token" {
			t.Fatal("missing authorization")
		}
		switch request.Method + " " + path {
		case "POST /api/agent/register":
			registers++
			var body map[string]any
			if json.NewDecoder(request.Body).Decode(&body) != nil || body["agent_mode"] != "cloudos" || body["instance_id"] != "cloudos" || body["current_system"] != "cloudos" || body["enrollment_token"] != "pair-once" || request.Header.Get("Authorization") != "" {
				t.Fatal("bad register")
			}
			return fleetReply(200, `{"terminal_id":9,"terminal_token":"local-token"}`)
		case "POST /api/agent/heartbeat":
			var body struct {
				Status       string
				OS           string `json:"current_system"`
				Instance     string `json:"instance_id"`
				Boot         string `json:"boot_id"`
				Systems      []fleet.System
				Capabilities []string
				Inventory    fleet.Inventory
				Metrics      fleet.Metrics
			}
			if json.NewDecoder(request.Body).Decode(&body) != nil || body.Status != "online_cloudos" || body.OS != "cloudos" || body.Instance != "cloudos" || body.Boot != testBootID || len(body.Systems) != 1 || body.Systems[0].Alias != "教室" || !slices.Contains(body.Capabilities, "reboot") || slices.Contains(body.Capabilities, "notify") || slices.Contains(body.Capabilities, "boot_system") || body.Inventory.Hostname != "test-host" || body.Metrics.UptimeSeconds != 50 {
				t.Fatalf("bad heartbeat %+v", body)
			}
			return fleetReply(200, `{"terminal_id":9}`)
		case "GET /api/agent/tasks?boot_id=" + testBootID:
			return fleetReply(200, `[{"id":25,"terminal_id":9,"type":"reboot","payload_json":"{\"delay_seconds\":120}"},{"id":26,"terminal_id":77,"type":"shutdown","payload_json":"{\"delay_seconds\":60}"}]`)
		case "POST /api/agent/tasks/25/progress":
			var result progress
			if json.NewDecoder(request.Body).Decode(&result) != nil || result.Status != "scheduled" {
				t.Fatal(result)
			}
			reports++
			if reports == 1 {
				return fleetReply(503, "local-token")
			}
			return fleetReply(200, `null`)
		default:
			t.Fatal("unexpected path", path)
			return nil, nil
		}
	})
	if err := agent.tick(t.Context()); err == nil || strings.Contains(err.Error(), "local-token") {
		t.Fatal("expected sanitized outage")
	}
	state, err := parseState(disk, agent.cfg, agent.machineID)
	if err != nil || len(state.Pending) != 1 {
		t.Fatal("lost pending receipt", err)
	}
	agent.state = state
	if err = agent.tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if actions != 1 || registers != 1 || reports != 2 || len(agent.state.Pending) != 0 {
		t.Fatal(actions, registers, reports)
	}
}

func TestFleetWaitAndQuickRestart(t *testing.T) {
	agent := testService(t)
	agent.state = credentials{Token: "bound", TerminalID: 9}
	agent.cfg.AllowPower = true
	called := false
	agent.power = func(_ context.Context, kind string, delay int) error {
		called = kind == "reboot" && delay == 3
		return nil
	}
	agent.client.Transport = fleetTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/agent/heartbeat":
			return fleetReply(200, `{"terminal_id":9,"task_wait":true}`)
		case "/api/agent/tasks":
			if req.URL.Query().Get("wait") != "1" {
				t.Error("no task wait")
			}
			return fleetReply(200, `[{"id":1,"terminal_id":9,"type":"reboot","payload_json":"{\"delay_seconds\":3}"}]`)
		default:
			return fleetReply(200, "{}")
		}
	})
	if err := agent.tick(t.Context()); err != nil || !called {
		t.Fatal(called, err)
	}
}

func TestFleetPowerPolicyAndStrictInput(t *testing.T) {
	agent := testService(t)
	for _, item := range []task{{Type: "reboot", Payload: `{"delay_seconds":60}`}, {Type: "cancel_shutdown", Payload: `{}`}, {Type: "boot_system", Payload: `{"instance_id":"win01"}`}, {Type: "notify", Payload: `{"message":"hi"}`}} {
		if result := agent.execute(t.Context(), item, nil); result.Status != "failed" {
			t.Fatal(item, result)
		}
	}
	agent.cfg.AllowPower = true
	for _, data := range []string{`null`, `{}`, `{"delay_seconds":61}`, `{"delay_seconds":60,"mode":"restore"}`, `{"delay_seconds":60,"delay_seconds":120}`, `{"delay_seconds":3660}`, `{"delay_seconds":60} {}`} {
		if result := agent.execute(t.Context(), task{Type: "shutdown", Payload: data}, nil); result.Status != "failed" {
			t.Fatal(data)
		}
	}
	agent.persist = func(credentials) error { return errors.New("disk full") }
	agent.state.TerminalID = 9
	if err := agent.process(t.Context(), []task{{ID: 3, TerminalID: 9, Type: "shutdown", Payload: `{"delay_seconds":60}`}}, nil); err == nil {
		t.Fatal("expected failed claim")
	}
}

func TestFleetBootRequiresExactLocalInventory(t *testing.T) {
	agent := testService(t)
	agent.cfg.AllowBoot = true
	agent.state.TerminalID = 9
	systems, caps := agent.systems(t.Context())
	if !slices.Contains(caps, "boot_system") {
		t.Fatal(caps)
	}
	for _, data := range []string{`{}`, `{"instance_id":"unknown"}`, `{"instance_id":"win01","alias":"wrong"}`, `{"instance_id":"win01","revision":"V2"}`, `{"instance_id":"win01","mode":"other"}`, `{"instance_id":"win01","message":"hi"}`} {
		if result := agent.execute(t.Context(), task{Type: "boot_system", Payload: data}, systems); result.Status != "failed" {
			t.Fatal(data)
		}
	}
	called := 0
	agent.boot = func(_ context.Context, payload fleet.Payload) error {
		called++
		if payload.InstanceID != "win01" || payload.Mode != "restore" || payload.Revision != "V1" {
			t.Fatal(payload)
		}
		return nil
	}
	item := task{ID: 7, TerminalID: 9, Type: "boot_system", Payload: `{"instance_id":"win01","alias":"教室","revision":"V1","mode":"restore"}`}
	if err := agent.process(t.Context(), []task{item, item}, systems); err != nil {
		t.Fatal(err)
	}
	if called != 1 || len(agent.state.Pending) != 1 || agent.state.Pending[0].Result.Status != "scheduled" {
		t.Fatal("false completion or replay")
	}
	agent.inventory = func(context.Context) ([]fleet.System, error) { return nil, errors.New("busy") }
	if systems, caps := agent.systems(t.Context()); len(systems) != 0 || slices.Contains(caps, "boot_system") {
		t.Fatal("advertised stale inventory")
	}
}

func TestFleetRequiresFrozenBootPayloadAndNoFalseFailureOnExit(t *testing.T) {
	agent := testService(t)
	agent.cfg.AllowBoot = true
	agent.state.TerminalID = 9
	systems, _ := agent.systems(t.Context())
	for _, data := range []string{`{"instance_id":"win01"}`, `{"instance_id":"win01","mode":"restore"}`, `{"instance_id":"win01","revision":"V1"}`} {
		if result := agent.execute(t.Context(), task{Type: "boot_system", Payload: data}, systems); result.Status != "failed" {
			t.Error("missing frozen target")
		}
	}
	if matchesSystem(systems, fleet.Payload{InstanceID: "win01", Mode: "persist", Revision: "V1"}) {
		t.Fatal("mode drift accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	agent.boot = func(context.Context, fleet.Payload) error { cancel(); return context.Canceled }
	job := task{ID: 42, TerminalID: 9, Type: "boot_system", Payload: `{"instance_id":"win01","mode":"restore","revision":"V1"}`}
	if err := agent.process(ctx, []task{job}, systems); !errors.Is(err, context.Canceled) || len(agent.state.Pending) != 1 || agent.state.Pending[0].Result.Status != "uncertain" || agent.state.LastBoot != 42 {
		t.Fatal("interrupted handoff was finalized or replayable")
	}
}

func TestFleetSystemCounters(t *testing.T) {
	var counters samples
	counters.update("cpu 10 0 10 80 0 0 0 0 0 0\n", 1000, 400, 100, 200, 10)
	metrics := counters.update("cpu 30 0 15 155 0 0 0 0 0 0\n", 1000, 400, 300, 600, 12)
	if metrics.CPUPercent != 25 || metrics.MemoryPercent != 60 || metrics.RXBytesPerSec != 100 || metrics.TXBytesPerSec != 200 || metrics.UptimeSeconds != 12 {
		t.Fatal(metrics)
	}
	reset := counters.update("bad", 0, 0, 0, 0, 0)
	if reset.RXBytesPerSec != 0 || reset.CPUPercent != 0 {
		t.Fatal(reset)
	}
}

func TestFleetRedirectDenied(t *testing.T) {
	agent := testService(t)
	agent.state.Token = "sensitive"
	calls := 0
	agent.client.Transport = fleetTransport(func(request *http.Request) (*http.Response, error) {
		calls++
		response, _ := fleetReply(307, "sensitive")
		response.Header.Set("Location", "http://127.0.0.1/other")
		return response, nil
	})
	if err := agent.request(t.Context(), "heartbeat", struct{}{}, nil); err == nil || calls != 1 || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("redirect followed or token leaked")
	}
}

func TestFleetFinalizedReceiptDoesNotBlockFollowingTask(t *testing.T) {
	agent := testService(t)
	agent.state = credentials{Token: "test", TerminalID: 9, Last: 8, Pending: []receipt{{ID: 8, Result: progress{Status: "scheduled"}}}}
	agent.client.Transport = fleetTransport(func(request *http.Request) (*http.Response, error) { return fleetReply(409, "already finalized") })
	if err := agent.flush(t.Context()); err != nil || len(agent.state.Pending) != 0 {
		t.Fatal("stale receipt blocked queue", err)
	}
	agent.cfg.AllowPower = true
	calls := 0
	agent.power = func(_ context.Context, kind string, delay int) error {
		if kind != "cancel_shutdown" || delay != 0 {
			t.Fatal(kind, delay)
		}
		calls++
		return nil
	}
	jobs := []task{{ID: 9, TerminalID: 9, Type: "cancel_shutdown", Payload: `{}`}, {ID: 8, TerminalID: 9, Type: "reboot", Payload: `{"delay_seconds":60}`}}
	if err := agent.process(t.Context(), jobs, nil); err != nil || calls != 1 || len(agent.state.Pending) != 1 || agent.state.Pending[0].Result.Status != "success" {
		t.Fatal("duplicate or missing action", err)
	}
}

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/shared/fleet"
)

const testMachine = "cb08036b-6234-4519-88f1-97f91b450130"

type stateFixture struct {
	path, dir string
	policy    map[string]any
}

func writeFixture(test *testing.T, path string, value any) []byte {
	test.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		test.Fatal(err)
	}
	return data
}

func newStateFixture(test *testing.T) stateFixture {
	test.Helper()
	base := test.TempDir()
	dir := filepath.Join(base, "persistent")
	if err := os.Mkdir(dir, 0700); err != nil {
		test.Fatal(err)
	}
	protectFixture(test, dir, false)
	fixture := stateFixture{filepath.Join(base, "agent.json"), dir, map[string]any{
		"server_url": "https://fleet.example", "instance_id": "lab", "state_dir": dir, "allow_power": true,
	}}
	writeFixture(test, fixture.path, fixture.policy)
	protectFixture(test, fixture.path, false)
	fixture.pair(test)
	return fixture
}

func (fixture stateFixture) pair(test *testing.T) {
	writeFixture(test, filepath.Join(fixture.dir, "pair.json"), map[string]string{
		"server_url": "https://fleet.example", "instance_id": "lab", "mac": deviceMAC, "enrollment_token": "one-use-code",
	})
}

func (fixture stateFixture) load(machine string) (Config, error) {
	return loadConfig(fixture.path, func() (string, error) { return machine, nil })
}

func (fixture stateFixture) service(test *testing.T) *Service {
	test.Helper()
	config, err := fixture.load(testMachine)
	if err != nil {
		test.Fatal(err)
	}
	service := NewService(config)
	service.sample = func(context.Context, string, string) (fleet.Inventory, fleet.Metrics) {
		return fleet.Inventory{MAC: deviceMAC, Hostname: "desk"}, fleet.Metrics{}
	}
	service.power = func(Task, bool) TaskProgressRequest {
		test.Fatal("unexpected power action")
		return TaskProgressRequest{}
	}
	service.client.http.Transport = offlineTransport(func(request *http.Request) string {
		switch request.URL.Path {
		case "/api/agent/register":
			if _, err := os.Lstat(filepath.Join(fixture.dir, "pair.json")); !errors.Is(err, os.ErrNotExist) {
				test.Fatal("pair input still reusable at registration")
			}
			return `{"terminal_id":8,"terminal_token":"bound-secret"}`
		case "/api/agent/heartbeat":
			if request.Header.Get("Authorization") != "Bearer bound-secret" {
				test.Fatal("wrong credential")
			}
			return `{"terminal_id":8}`
		case "/api/agent/tasks":
			return `[]`
		default:
			test.Fatal("unexpected endpoint")
		}
		return ""
	})
	return service
}

func TestExternalRollbackAndReplay(test *testing.T) {
	fixture := newStateFixture(test)
	policy := writeFixture(test, fixture.path, fixture.policy)
	service := fixture.service(test)
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	task := Task{ID: 52, Type: "reboot", PayloadJSON: `{"delay_seconds":60}`}
	service.power = func(action Task, enabled bool) TaskProgressRequest {
		if !enabled || action != task {
			test.Fatal("wrong power action")
		}
		if result, _ := fixture.service(test).dispatch(task); result.ErrorCode != "POWER_UNCONFIRMED" {
			test.Fatal("missing write-ahead receipt")
		}
		return TaskProgressRequest{Status: "scheduled", Stage: "scheduled"}
	}
	if result, _ := service.dispatch(task); result.Status != "scheduled" {
		test.Fatal(result.Status)
	}
	if err := service.applySettings(fleet.Settings{ServerURL: "https://wrong.example", EnrollmentToken: "replacement"}); err == nil {
		test.Fatal("rebound through IPC")
	}
	actual, err := os.ReadFile(fixture.path)
	if err != nil || !bytes.Equal(actual, policy) {
		test.Fatal("generic configuration changed")
	}
	if err := os.WriteFile(fixture.path, policy, 0600); err != nil {
		test.Fatal(err)
	}
	restored := fixture.service(test)
	if restored.config.TerminalID != 8 || restored.config.TerminalToken != "bound-secret" || restored.config.EnrollmentToken != "" {
		test.Fatal("identity did not survive rollback")
	}
	encoded, err := json.Marshal(restored.config)
	if err != nil || bytes.Contains(encoded, []byte("bound-secret")) || bytes.Contains(encoded, []byte("power_receipts")) {
		test.Fatal("external credentials serializable as generic configuration")
	}
	if result, _ := restored.dispatch(task); result.Status != "scheduled" {
		test.Fatal("receipt lost")
	}
	data, err := os.ReadFile(filepath.Join(fixture.dir, "identity.json"))
	if err != nil || bytes.Contains(data, []byte("one-use-code")) || bytes.Contains(data, []byte(testMachine)) {
		test.Fatal("invalid private state")
	}
}

func TestExternalBindingAndLoss(test *testing.T) {
	fixture := newStateFixture(test)
	service := fixture.service(test)
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	for _, machine := range []string{"", "00000000-0000-0000-0000-000000000000", "cb08036b-6234-4519-88f1-97f91b450131"} {
		if _, err := fixture.load(machine); err == nil {
			test.Fatal("accepted missing or cloned machine")
		}
	}
	for field, value := range map[string]any{"instance_id": "different", "server_url": "https://other.example", "mac": "02:00:00:00:00:03", "terminal_token": "leak", "enrollment_token": "leak", "terminal_id": 99, "power_receipts": []any{1}} {
		original, present := fixture.policy[field]
		fixture.policy[field] = value
		writeFixture(test, fixture.path, fixture.policy)
		if _, err := fixture.load(testMachine); err == nil {
			test.Fatal("accepted wrong policy", field)
		}
		if present {
			fixture.policy[field] = original
		} else {
			delete(fixture.policy, field)
		}
	}
	writeFixture(test, fixture.path, fixture.policy)
	if err := os.Remove(filepath.Join(fixture.dir, "identity.json")); err != nil {
		test.Fatal(err)
	}
	if _, err := fixture.load(testMachine); err == nil {
		test.Fatal("missing state allowed")
	}
	service.client.http.Transport = offlineTransport(func(*http.Request) string { test.Fatal("used credential after loss"); return "" })
	if err := service.runCycle(test.Context()); err == nil {
		test.Fatal("running service ignored state loss")
	}
	if result, _ := service.dispatch(Task{ID: 70, Type: "cancel_shutdown", PayloadJSON: `{}`}); result.Status != "failed" {
		test.Fatal("continued with lost state")
	}
	fixture.pair(test)
	if _, err := fixture.load(testMachine); err == nil {
		test.Fatal("stale pairing input permitted automatic re-enrollment after state loss")
	}
}

func TestExternalWrongMACAndStaleWriter(test *testing.T) {
	fixture := newStateFixture(test)
	service := fixture.service(test)
	service.sample = func(context.Context, string, string) (fleet.Inventory, fleet.Metrics) {
		return fleet.Inventory{MAC: "02:00:00:00:00:02"}, fleet.Metrics{}
	}
	service.client.http.Transport = offlineTransport(func(*http.Request) string { test.Fatal("sent pairing code from another device"); return "" })
	if err := service.runCycle(test.Context()); err == nil {
		test.Fatal("accepted wrong MAC")
	}
	service = fixture.service(test)
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	stale := fixture.service(test)
	service.power = func(Task, bool) TaskProgressRequest { return TaskProgressRequest{Status: "scheduled"} }
	task := Task{ID: 42, Type: "reboot", PayloadJSON: `{"delay_seconds":60}`}
	if result, _ := service.dispatch(task); result.Status != "scheduled" {
		test.Fatal(result.Status)
	}
	if result, _ := stale.dispatch(task); result.Status != "failed" {
		test.Fatal("stale writer replaced durable receipt")
	}
}

func TestExternalContentionStopsPower(test *testing.T) {
	fixture := newStateFixture(test)
	service := fixture.service(test)
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	guard, err := os.OpenFile(filepath.Join(fixture.dir, "binding.key"), os.O_RDWR, 0)
	if err != nil {
		test.Fatal(err)
	}
	defer guard.Close()
	if err := lockState(guard); err != nil {
		test.Fatal(err)
	}
	result, _ := service.dispatch(Task{ID: 43, Type: "reboot", PayloadJSON: `{"delay_seconds":60}`})
	if result.ErrorCode != "STORAGE_ERROR" {
		test.Fatal("power preflight ignored concurrent state writer")
	}
}

func TestExternalRejectReceiptCorruption(test *testing.T) {
	fixture := newStateFixture(test)
	service := fixture.service(test)
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	path := filepath.Join(fixture.dir, "identity.json")
	data, err := os.ReadFile(path)
	if err != nil {
		test.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		test.Fatal(err)
	}
	state["power_receipts"] = []any{map[string]any{"id": 0}}
	writeFixture(test, path, state)
	if _, err := fixture.load(testMachine); err == nil {
		test.Fatal("malformed power receipt accepted")
	}
}

func TestExternalGuardAndPolicy(test *testing.T) {
	for _, kind := range []string{"weak-policy", "linked-policy", "weak-key", "lost-key", "wrong-key"} {
		test.Run(kind, func(test *testing.T) {
			fixture := newStateFixture(test)
			service := fixture.service(test)
			if err := service.runCycle(test.Context()); err != nil {
				test.Fatal(err)
			}
			key := filepath.Join(fixture.dir, "binding.key")
			switch kind {
			case "weak-policy":
				protectFixture(test, fixture.path, true)
			case "linked-policy":
				if err := os.Link(fixture.path, fixture.path+"-alias"); err != nil {
					test.Fatal(err)
				}
			case "weak-key":
				protectFixture(test, key, true)
			case "lost-key":
				if err := os.Remove(key); err != nil {
					test.Fatal(err)
				}
			case "wrong-key":
				if err := os.WriteFile(key, bytes.Repeat([]byte{1}, 32), 0600); err != nil {
					test.Fatal(err)
				}
			}
			if _, err := fixture.load(testMachine); err == nil {
				test.Fatal("unsafe key or policy accepted")
			}
		})
	}
}

func TestExternalPairingConsumedBeforeFailure(test *testing.T) {
	fixture := newStateFixture(test)
	service := fixture.service(test)
	calls := 0
	service.client.http.Transport = receiptTransport(func(*http.Request) int { calls++; return 503 })
	for range 2 {
		if err := service.runCycle(test.Context()); err == nil {
			test.Fatal("registration should fail")
		}
	}
	if calls != 1 {
		test.Fatal("retried consumed pairing", calls)
	}
	fixture.pair(test)
	if _, err := fixture.load(testMachine); err == nil {
		test.Fatal("ambiguous pairing automatically resumed")
	}
}

func TestExternalUnsafePaths(test *testing.T) {
	for _, kind := range []string{"weak-dir", "weak-pair", "weak-state", "hardlink", "linked-dir", "linked-pair", "linked-state", "relative", "wrong-pair", "missing-pair"} {
		test.Run(kind, func(test *testing.T) {
			fixture := newStateFixture(test)
			pair := filepath.Join(fixture.dir, "pair.json")
			state := filepath.Join(fixture.dir, "identity.json")
			if kind == "weak-state" || kind == "linked-state" {
				if err := fixture.service(test).runCycle(test.Context()); err != nil {
					test.Fatal(err)
				}
			}
			switch kind {
			case "weak-dir":
				protectFixture(test, fixture.dir, true)
			case "weak-pair":
				protectFixture(test, pair, true)
			case "weak-state":
				protectFixture(test, state, true)
			case "hardlink":
				if err := os.Link(pair, filepath.Join(fixture.dir, "copy")); err != nil {
					test.Fatal(err)
				}
			case "linked-dir", "linked-pair", "linked-state":
				path := map[string]string{"linked-dir": fixture.dir, "linked-pair": pair, "linked-state": state}[kind]
				if err := os.Rename(path, path+"-real"); err != nil {
					test.Fatal(err)
				}
				if err := os.Symlink(path+"-real", path); err != nil {
					test.Skip(err)
				}
			case "relative":
				fixture.policy["state_dir"] = "../persistent"
				writeFixture(test, fixture.path, fixture.policy)
			case "wrong-pair":
				fixture.policy["server_url"] = "https://wrong.example"
				writeFixture(test, fixture.path, fixture.policy)
			case "missing-pair":
				if err := os.Remove(pair); err != nil {
					test.Fatal(err)
				}
			}
			if _, err := fixture.load(testMachine); err == nil {
				test.Fatal("unsafe external state accepted")
			}
		})
	}
}

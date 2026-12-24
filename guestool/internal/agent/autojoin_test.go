package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"clouddesktop/shared/autojoin"
	"clouddesktop/shared/fleet"
)

func joinService(test *testing.T, config Config) *Service {
	test.Helper()
	service := NewService(config)
	service.sample = func(context.Context, string, string) (fleet.Inventory, fleet.Metrics) {
		return fleet.Inventory{MAC: deviceMAC, Hostname: "desk"}, fleet.Metrics{}
	}
	service.readBootID = func() (string, error) { return "boot", nil }
	service.join = func(context.Context, autojoin.Request, string) (autojoin.Binding, error) {
		test.Fatal("unexpected join")
		return autojoin.Binding{}, nil
	}
	service.find = func(context.Context, string) (string, error) {
		test.Fatal("unexpected rediscovery")
		return "", nil
	}
	return service
}

func TestAutoJoinWaitRestartApproveAndReconnect(test *testing.T) {
	config := testConfig(test, map[string]any{"auto_join": true, "instance_id": "lab"})
	service := joinService(test, config)
	var first autojoin.Request
	service.join = func(_ context.Context, req autojoin.Request, pin string) (autojoin.Binding, error) {
		disk, err := LoadConfig(config.path)
		if err != nil || len(req.Secret) != 64 || req.Secret != disk.JoinSecret || req.OS != runtime.GOOS || req.MAC != deviceMAC || req.Name != "desk" || req.InstanceID != "lab" || req.Ticket != "" || pin != "" {
			test.Fatal("request not durable or incorrect", err)
		}
		first = req
		return autojoin.Binding{}, fmt.Errorf("pending: %w", autojoin.ErrPending)
	}
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	status := service.local.Status()
	data, _ := json.Marshal(status)
	if first.Secret == "" || strings.Contains(string(data), first.Secret) || status.Terminal.LANStatus != "等待管理端批准" || status.LastError != "" || status.Terminal.Online {
		test.Fatal("invalid waiting status")
	}
	pending, err := LoadConfig(config.path)
	if err != nil || pending.ServerURL != "" || pending.TerminalID != 0 || pending.TerminalToken != "" {
		test.Fatal("premature binding", err)
	}
	var hits atomic.Int32
	var denied atomic.Bool
	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		bound, err := LoadConfig(config.path)
		if err != nil || bound.JoinSecret != "" || bound.TerminalID != 42 || bound.TerminalToken != "approved" || bound.ServerPin == "" || bound.ServerURL != "https://"+request.Host || request.Header.Get("Authorization") != "Bearer approved" {
			test.Error("credential used before durable binding", err)
		}
		hits.Add(1)
		if denied.Load() {
			writer.WriteHeader(401)
		} else if request.URL.Path == "/api/agent/heartbeat" {
			fmt.Fprint(writer, `{"terminal_id":42}`)
		} else if request.URL.Path == "/api/agent/tasks" {
			fmt.Fprint(writer, `[]`)
		} else {
			test.Error("unexpected request")
		}
	})
	original := httptest.NewTLSServer(handler)
	defer original.Close()
	pin := fmt.Sprintf("%x", sha256.Sum256(original.Certificate().Raw))
	service = joinService(test, pending)
	service.join = func(_ context.Context, req autojoin.Request, got string) (autojoin.Binding, error) {
		if req != first || got != "" {
			test.Fatal("restart changed request")
		}
		return autojoin.Binding{URL: original.URL, Pin: pin, TerminalID: 42, Token: "approved"}, nil
	}
	if err := service.runCycle(test.Context()); err != nil || hits.Load() != 2 || !service.local.Status().Terminal.Online {
		test.Fatal("approval did not start pinned heartbeat", err)
	}
	bound, err := LoadConfig(config.path)
	if err != nil || bound.ServerPin != pin || bound.DeviceMAC != deviceMAC {
		test.Fatal("lost pin or hardware binding", err)
	}
	service = joinService(test, bound)
	denied.Store(true)
	if err := service.runCycle(test.Context()); !errors.Is(err, responseStatus(401)) {
		test.Fatal("authentication failure must not cause rediscovery", err)
	}
	denied.Store(false)
	original.Close()
	moved := httptest.NewTLSServer(handler)
	defer moved.Close()
	service.find = func(_ context.Context, got string) (string, error) {
		if got != pin {
			test.Fatal("rediscovery not scoped to saved pin")
		}
		return moved.URL, nil
	}
	service.runCycle(test.Context())
	if err := service.runCycle(test.Context()); err != nil || !service.local.Status().Terminal.Online || service.config.ServerURL != moved.URL || service.config.ServerPin != pin {
		test.Fatal("same-manager migration failed", err)
	}
}

func TestAutoJoinApprovedInstance(test *testing.T) {
	for _, example := range []struct {
		name, configured, returned, want string
		reject                           bool
	}{
		{"assigned", "", "lab-01", "lab-01", false},
		{"matching", "lab-01", "lab-01", "lab-01", false},
		{"legacy explicit", "lab-01", "", "lab-01", false},
		{"legacy empty", "", "", "", false},
		{"mismatch", "lab-01", "lab-02", "lab-01", true},
		{"reserved", "", "cloudos", "", true},
		{"malformed", "", " lab-01 ", "", true},
	} {
		test.Run(example.name, func(test *testing.T) {
			config := testConfig(test, map[string]any{"auto_join": true, "instance_id": example.configured})
			var beats atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if example.reject {
					test.Error("used rejected identity")
				}
				if request.URL.Path == "/api/agent/heartbeat" {
					var beat HeartbeatRequest
					if json.NewDecoder(request.Body).Decode(&beat) != nil || beat.InstanceID != example.want || !slices.Equal(beat.Capabilities, []string{"notify", "assist"}) {
						test.Error("wrong instance or additional capabilities")
					}
					beats.Add(1)
					fmt.Fprint(writer, `{"terminal_id":42}`)
				} else {
					fmt.Fprint(writer, `[]`)
				}
			}))
			defer server.Close()
			service := joinService(test, config)
			service.join = func(_ context.Context, req autojoin.Request, pin string) (autojoin.Binding, error) {
				if req.InstanceID != example.configured {
					test.Fatal("changed requested instance")
				}
				return autojoin.Binding{URL: server.URL, Pin: fmt.Sprintf("%x", sha256.Sum256(server.Certificate().Raw)), TerminalID: 42, Token: "approved", InstanceID: example.returned}, nil
			}
			cycleErr := service.runCycle(test.Context())
			disk, err := LoadConfig(config.path)
			if err != nil || disk.InstanceID != example.want || disk.AllowPower || disk.AllowReturn || disk.CloudOSDefaultBootConfirmed {
				test.Fatal("incorrect persisted instance or permissions", err)
			}
			if example.reject {
				if !errors.Is(cycleErr, errBinding) || disk.JoinSecret == "" || disk.TerminalToken != "" || disk.TerminalID != 0 || service.client.token != "" {
					test.Fatal("invalid approval not rejected atomically", cycleErr)
				}
				return
			}
			if cycleErr != nil || disk.TerminalID != 42 || joinService(test, disk).runCycle(test.Context()) != nil || beats.Load() != 2 {
				test.Fatal("approval or restart failed", cycleErr)
			}
		})
	}
}

func TestAutoJoinFailsClosed(test *testing.T) {
	for _, raw := range []string{
		`{"auto_join":true,"terminal_id":42}`, `{"auto_join":true,"terminal_token":"old"}`,
		`{"auto_join":true,"state_dir":"missing"}`, `{"auto_join":true,"enrollment_token":"manual"}`,
		`{"auto_join":true,"join_secret":"bad"}`, `{"auto_join":true,"server_pin":"bad"}`,
		`{"auto_join":true,"server_url":"https://127.0.0.1","terminal_token":"old","terminal_id":42}`,
		`{"auto_join":true,"join_secret":"` + strings.Repeat("0", 64) + `","device_mac":"` + deviceMAC + `"}`,
		`{"server_url":"https://host","server_pin":"bad","terminal_token":"old"}`,
	} {
		path := filepath.Join(test.TempDir(), "agent.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			test.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			test.Fatal("accepted incomplete or unprotected identity")
		}
	}
	config := testConfig(test, map[string]any{"auto_join": true})
	service := joinService(test, config)
	service.config.path = filepath.Join(test.TempDir(), "missing", "agent.json")
	if service.runCycle(test.Context()) == nil {
		test.Fatal("ignored unavailable credential storage")
	}
	service = joinService(test, config)
	service.join = func(_ context.Context, req autojoin.Request, pin string) (autojoin.Binding, error) {
		if req.InstanceID != "" || req.Ticket != "" {
			test.Fatal("unexpected instance or bypass ticket")
		}
		return autojoin.Binding{}, autojoin.ErrPending
	}
	if err := service.runCycle(test.Context()); err != nil {
		test.Fatal(err)
	}
	secret := service.config.JoinSecret
	if err := service.applySettings(fleet.Settings{Name: "changed"}); err != nil || service.config.JoinSecret != secret {
		test.Fatal("name edit broke pending enrollment", err)
	}
	clone := joinService(test, service.config)
	clone.sample = func(context.Context, string, string) (fleet.Inventory, fleet.Metrics) {
		return fleet.Inventory{MAC: "02:00:00:00:00:02"}, fleet.Metrics{}
	}
	if clone.runCycle(test.Context()) == nil {
		test.Fatal("reused pending secret on another device")
	}
	if err := service.applySettings(fleet.Settings{ServerURL: "https://manual.example", EnrollmentToken: "manual"}); err != nil || service.config.AutoJoin || service.config.JoinSecret != "" || service.config.ServerPin != "" {
		test.Fatal("explicit manual settings did not replace automatic enrollment", err)
	}
}

func TestAutoJoinInvalidApprovalAndStorageFailure(test *testing.T) {
	config := testConfig(test, map[string]any{"auto_join": true})
	service := joinService(test, config)
	var secret string
	result := autojoin.Binding{URL: "http://127.0.0.1", Pin: strings.Repeat("a", 64), Token: "issued", TerminalID: 42}
	service.join = func(_ context.Context, req autojoin.Request, pin string) (autojoin.Binding, error) {
		if secret != "" && secret != req.Secret {
			test.Fatal("request rotated on failed approval")
		}
		secret = req.Secret
		return result, nil
	}
	if err := service.runCycle(test.Context()); !errors.Is(err, errBinding) {
		test.Fatal("insecure approval accepted", err)
	}
	result.URL, result.Pin = "https://127.0.0.1", "bad"
	if err := service.runCycle(test.Context()); !errors.Is(err, errBinding) {
		test.Fatal("invalid pin accepted", err)
	}
	result.Pin = strings.Repeat("a", 64)
	service.config.path = filepath.Join(test.TempDir(), "missing", "agent.json")
	if service.runCycle(test.Context()) == nil || service.client.token != "" || service.config.TerminalID != 0 || service.config.JoinSecret != secret {
		test.Fatal("undurable approval became active")
	}
}

func TestAutoJoinPinnedMismatchAndManualIsolation(test *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		test.Error("sent credentials to manager with different certificate")
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	pin := strings.Repeat("a", 64)
	service := joinService(test, testConfig(test, map[string]any{
		"auto_join": true, "server_url": server.URL, "server_pin": pin, "terminal_id": 42,
		"terminal_token": "private", "mac": deviceMAC, "device_mac": deviceMAC,
	}))
	service.find = func(_ context.Context, got string) (string, error) {
		if got != pin {
			test.Fatal("lost pin")
		}
		return "http://127.0.0.1", nil
	}
	if service.runCycle(test.Context()) == nil || service.config.ServerURL != server.URL || service.config.ServerPin != pin || service.config.TerminalToken != "private" {
		test.Fatal("replaced binding after certificate mismatch")
	}
	manual := joinService(test, testConfig(test, map[string]any{"server_url": server.URL, "terminal_token": "old"}))
	manual.client.http.Transport = receiptTransport(func(request *http.Request) int { return 401 })
	if err := manual.runCycle(test.Context()); !errors.Is(err, responseStatus(401)) || manual.config.AutoJoin {
		test.Fatal("manual credential was not preserved", err)
	}
}

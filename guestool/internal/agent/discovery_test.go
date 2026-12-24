package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestDiscoveryIsExplicitAndSurvivesSettings(test *testing.T) {
	const server = "http://127.0.0.1:8080"
	for _, fields := range []map[string]any{
		{"server_url": server},
		{"server_url": server, "discovery_interface": "测试网卡"},
	} {
		config := testConfig(test, fields)
		if config.AllowDiscovery {
			test.Fatal("unexpected opt-in")
		}
	}
	path := filepath.Join(test.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"http://127.0.0.1:8080","allow_discovery":true,"discovery_interface":"  "}`), 0600); err != nil {
		test.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		test.Fatal("no selected interface")
	}
	config := testConfig(test, map[string]any{"server_url": server, "allow_discovery": true, "discovery_interface": "测试网卡"})
	if err := NewService(config).applySettings(fleet.Settings{ServerURL: server, Name: "设备"}); err != nil {
		test.Fatal(err)
	}
	stored, err := LoadConfig(config.path)
	if err != nil || !stored.AllowDiscovery || stored.DiscoveryInterface != "测试网卡" {
		test.Fatal("discovery configuration lost", err)
	}
}

func TestDiscoveryLifecycle(test *testing.T) {
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	calls := 0
	serve := func(ctx context.Context, iface string) error {
		calls++
		if iface != "测试网卡" {
			test.Fatal("wrong interface")
		}
		cancel()
		return nil
	}
	config := Config{DiscoveryInterface: "测试网卡"}
	config.runDiscovery(ctx, serve)
	if calls != 0 {
		test.Fatal("responded without opt-in")
	}
	config.AllowDiscovery = true
	config.runDiscovery(ctx, serve)
	if calls != 1 {
		test.Fatal("missing or repeated responder")
	}
}

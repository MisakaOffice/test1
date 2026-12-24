package cloudfleet

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestTransferBusyProtectsPower(t *testing.T) {
	agent := testService(t)
	caps := []string{"boot_system", "reboot", "shutdown", "cancel_shutdown"}
	agent.cfg.AllowLAN = true
	agent.lanStatus = func(context.Context) (string, error) { return "接收端 · 安装中", nil }
	status, limited := agent.transferState(t.Context(), slices.Clone(caps))
	if status == "" || !slices.Equal(limited, []string{"cancel_shutdown"}) {
		t.Fatal(status, limited)
	}
	agent.cfg.AllowLAN = false
	agent.cfg.AllowPower = true
	agent.power = func(context.Context, string, int) error { t.Fatal("power during manual transfer"); return nil }
	if result := agent.execute(t.Context(), task{Type: "reboot", Payload: `{"delay_seconds":60}`}, nil); result.Status != "failed" {
		t.Fatal(result)
	}
	agent.cfg.AllowLAN = true
	agent.lanStatus = func(context.Context) (string, error) { return lanIdleSummary, nil }
	_, limited = agent.transferState(t.Context(), slices.Clone(caps))
	if !slices.Contains(limited, "lan_prepare") || !slices.Contains(limited, "boot_system") {
		t.Fatal(limited)
	}
	agent.inventory = func(context.Context) ([]fleet.System, error) { return nil, context.Canceled }
	if inventory, _ := agent.systems(t.Context()); inventory != nil {
		t.Fatal("failed inventory misreported as empty")
	}
}

func TestLANAgentPolicyAndClaim(t *testing.T) {
	agent := testService(t)
	system := fleet.System{ID: "main", Alias: "lab", OS: "windows", Mode: "restore", Revision: "V1 r4", LineageID: "lab", V0SHA256: strings.Repeat("a", 64), ContentSHA256: strings.Repeat("b", 64)}
	systems := []fleet.System{system}
	target := fleet.Payload{InstanceID: system.ID, Alias: system.Alias, Mode: system.Mode, Revision: system.Revision, LineageID: system.LineageID, V0SHA256: system.V0SHA256, ContentSHA256: system.ContentSHA256}
	data, _ := json.Marshal(target)
	job := task{Type: "lan_receiver", ID: 12, TerminalID: 5, Payload: string(data)}
	agent.state.TerminalID = 5
	calls := 0
	agent.prepareLAN = func(_ context.Context, role string, got fleet.Payload) (string, error) {
		calls++
		if role != "receiver" || got != target {
			t.Fatal(role, got)
		}
		return "", ErrLANUncertain
	}
	if result := agent.execute(t.Context(), job, systems); result.Status != "failed" || calls != 0 {
		t.Fatal(result)
	}
	agent.cfg.AllowLAN = true
	bad := job
	bad.Payload = strings.Replace(job.Payload, system.ContentSHA256, "", 1)
	if result := agent.execute(t.Context(), bad, systems); result.Status != "failed" || calls != 0 {
		t.Fatal(result)
	}
	if err := agent.process(t.Context(), []task{job, job}, systems); err != nil || calls != 1 || len(agent.state.Pending) != 1 || agent.state.Pending[0].Result.Status != "uncertain" {
		t.Fatal(calls, agent.state.Pending, err)
	}
}

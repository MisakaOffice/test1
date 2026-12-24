package cloudfleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

const (
	execWin = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	execLin = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type simulatedRuntime struct {
	test    *testing.T
	results map[string]string
	calls   []string
	inputs  []string
	after   func(string)
}

func newSimulatedRuntime(test *testing.T) *simulatedRuntime {
	return &simulatedRuntime{test: test, results: map[string]string{
		"maintenance status":              `{"environment":"installed","capabilities":["pool-inventory","pool-inspect","pool-p3-layers","pool-p3-check","pool-p3-start","pool-win-check","pool-win-start"]}`,
		"discover":                        `{"systems":[{"id":"main","name":"主桌面","os_type":"windows","materialization_mode":"factory-native"}]}`,
		"desktop-status --system-id main": `{"systemId":"main","ready":true,"mode":"restore","baseline":"factory-baseline","factoryBaseline":{"id":"factory-baseline"},"imageUpdates":{"version":"V1","draft":false,"publishedRevision":4,"publishedReleaseId":"release4"}}`,
		"maintenance pool-inventory":      `{"schemaVersion":1,"systems":[{"instanceId":"` + execWin + `","name":"Office","osType":"windows","version":"V1 r3","defaultSlot":"V1","v1Revision":3,"busy":false},{"instanceId":"` + execLin + `","name":"Debian","osType":"linux","source":"linux-p3","version":"V1 r7","defaultSlot":"V1","busy":false}]}`,
		"maintenance pool-inspect":        `{"instanceId":"` + execWin + `","name":"Office","osType":"windows","version":"V1 r3","defaultSlot":"V1","v1Revision":3,"busy":false,"bootDeploymentReserved":true,"bootState":"firmware-registered","artifacts":[{"role":"v0"},{"role":"v1"},{"role":"active"},{"role":"boot-config"}]}`,
		"maintenance pool-p3-layers":      `{"instanceId":"` + execLin + `","defaultSlot":"v1","defaultMode":"persist","hasV1":true,"currentRevision":7,"nextRevision":8,"hasPersistentLayer":false,"conflictWithV1":false,"draftArmed":false}`,
		"maintenance pool-p3-check":       `{"source":"linux-p3","instanceId":"` + execLin + `","status":"checked"}`,
		"maintenance pool-p3-start":       `{"source":"linux-p3","instanceId":"` + execLin + `","mode":"persist","status":"reboot-requested"}`,
		"maintenance pool-win-check":      `{"instanceId":"` + execWin + `","status":"checked"}`,
		"maintenance pool-win-start":      `{"instanceId":"` + execWin + `","mode":"restore","status":"reboot-requested"}`,
	}}
}

func (sim *simulatedRuntime) run(ctx context.Context, args []string, input []byte) ([]byte, error) {
	sim.test.Helper()
	key := strings.Join(args, " ")
	sim.calls = append(sim.calls, key)
	sim.inputs = append(sim.inputs, string(input))
	result, ok := sim.results[key]
	if !ok {
		sim.test.Fatalf("unexpected command %s", key)
	}
	if sim.after != nil {
		sim.after(key)
	}
	return []byte(fmt.Sprintf(`{"protocol":1,"command":%q,"ok":true,"result":%s}`, args[0], result)), ctx.Err()
}

func (sim *simulatedRuntime) starts() int {
	count := 0
	for _, key := range sim.calls {
		if strings.Contains(key, "-start") {
			count++
		}
	}
	return count
}

func TestExecutorImportedWindowsMode(test *testing.T) {
	sim := newSimulatedRuntime(test)
	for _, command := range []string{"maintenance pool-inventory", "maintenance pool-inspect"} {
		sim.results[command] = strings.Replace(sim.results[command], `"name":"Office"`, `"name":"Office","defaultMode":"persist"`, 1)
	}
	sim.results["maintenance pool-win-start"] = strings.Replace(sim.results["maintenance pool-win-start"], "restore", "persist", 1)
	target := fleet.Payload{InstanceID: execWin, Mode: "restore", Revision: "V1 r3"}
	if err := fleetExecutor(sim.run).boot(test.Context(), target); err == nil || sim.starts() != 0 {
		test.Fatal("stale mode was submitted", err)
	}
	target.Mode = "persist"
	if err := fleetExecutor(sim.run).boot(test.Context(), target); err != nil || sim.starts() != 1 {
		test.Fatal("persistent Windows boot failed", err)
	}
}

func TestExecutorInventoryAndBoot(test *testing.T) {
	sim := newSimulatedRuntime(test)
	sim.results["desktop-start --system-id main"] = sim.results["desktop-status --system-id main"]
	want := []fleet.System{
		{ID: "main", Name: "主桌面", OS: "windows", Alias: "主桌面", Mode: "restore", Revision: "V1 r4", LANEligible: true},
		{ID: execWin, Name: "Office", OS: "windows", Alias: "Office", Mode: "restore", Revision: "V1 r3"},
		{ID: execLin, Name: "Debian", OS: "linux", Alias: "Debian", Mode: "persist", Revision: "V1 r7", LANEligible: true},
	}
	got, err := fleetExecutor(sim.run).inventory(test.Context())
	if err != nil || !slices.Equal(got, want) || sim.starts() != 0 {
		test.Fatalf("inventory: %+v, %v", got, err)
	}
	for _, system := range want {
		sim.calls, sim.inputs = nil, nil
		target := fleet.Payload{InstanceID: system.ID, Mode: system.Mode, Revision: system.Revision}
		if err := fleetExecutor(sim.run).boot(test.Context(), target); err != nil || sim.starts() != 1 {
			test.Fatalf("boot %s: %v, calls %v", system.ID, err, sim.calls)
		}
		last := len(sim.calls) - 1
		if system.ID == "main" {
			if sim.calls[last] != "desktop-start --system-id main" || sim.inputs[last] != "" {
				test.Fatal("invalid desktop command")
			}
			continue
		}
		family := "maintenance pool-win"
		fields := 2
		if system.OS == "linux" {
			family, fields = "maintenance pool-p3", 3
		}
		var input map[string]string
		if !slices.Contains(sim.calls[:last], family+"-check") || sim.calls[last] != family+"-start" || json.Unmarshal([]byte(sim.inputs[last]), &input) != nil || len(input) != fields || input["mode"] != system.Mode || input["instanceId"] != system.ID || fields == 3 && input["source"] != "linux-p3" {
			test.Fatalf("invalid preflight/start %v %v", sim.calls, sim.inputs)
		}
	}
}

func TestExecutorRejectsUnsafeTargets(test *testing.T) {
	for _, target := range []fleet.Payload{
		{Alias: "Debian", Mode: "restore", Revision: "V1 r7"},
		{InstanceID: "--help", Mode: "restore", Revision: "V1 r7"},
		{InstanceID: execLin, Mode: "draft", Revision: "V1 r7"},
		{InstanceID: execLin, Mode: "persist"},
		{InstanceID: execLin, Mode: "persist", Revision: "V1 r6"},
		{InstanceID: "missing", Mode: "persist", Revision: "V1 r7"},
		{InstanceID: "main", Mode: "persist", Revision: "V1 r4"},
	} {
		sim := newSimulatedRuntime(test)
		if err := fleetExecutor(sim.run).boot(test.Context(), target); err == nil || sim.starts() != 0 {
			test.Fatalf("unsafe request %+v", target)
		}
	}
}

func TestExecutorFailsClosed(test *testing.T) {
	for _, fault := range []struct{ key, from, to string }{
		{"maintenance status", `installed`, `live`},
		{"maintenance status", `pool-p3-start`, `unavailable`},
		{"maintenance pool-inventory", execWin, execLin},
		{"maintenance pool-inventory", `"schemaVersion":1`, `"schemaVersion":1,"pendingOperation":{}`},
		{"maintenance pool-inventory", `"busy":false`, `"busy":true`},
		{"maintenance pool-p3-layers", `"draftArmed":false`, `"draftArmed":true`},
		{"maintenance pool-p3-layers", `"draftArmed":false`, `"draftArmed":false,"draft":{}`},
		{"maintenance pool-p3-layers", `"conflictWithV1":false`, `"conflictWithV1":true`},
		{"maintenance pool-p3-layers", `"hasPersistentLayer":false`, `"hasPersistentLayer":true,"persistentSlot":"v1"`},
		{"maintenance pool-p3-layers", `"currentRevision":7`, `"currentRevision":8`},
		{"maintenance pool-p3-check", `checked`, `recovery-required`},
		{"maintenance pool-p3-check", execLin, execWin},
		{"maintenance pool-p3-check", `"status":"checked"`, `"status":"failed","status":"checked"`},
	} {
		sim := newSimulatedRuntime(test)
		sim.results[fault.key] = strings.ReplaceAll(sim.results[fault.key], fault.from, fault.to)
		target := fleet.Payload{InstanceID: execLin, Mode: "persist", Revision: "V1 r7"}
		if err := fleetExecutor(sim.run).boot(test.Context(), target); err == nil || sim.starts() != 0 {
			test.Fatalf("unsafe state accepted: %+v", fault)
		}
	}
}

func TestExecutorRechecksAndNeverRetriesSubmission(test *testing.T) {
	for _, changed := range []bool{true, false} {
		sim := newSimulatedRuntime(test)
		sim.results["maintenance pool-win-start"] = `{"status":"success"}`
		sim.after = func(command string) {
			if changed && command == "maintenance pool-win-check" {
				sim.results["maintenance pool-inventory"] = `{"schemaVersion":1,"systems":[]}`
			}
		}
		err := fleetExecutor(sim.run).boot(test.Context(), fleet.Payload{InstanceID: execWin, Mode: "restore", Revision: "V1 r3"})
		if err == nil || changed && sim.starts() != 0 || !changed && sim.starts() != 1 {
			test.Fatalf("changed=%t, err=%v, calls=%v", changed, err, sim.calls)
		}
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	sim := newSimulatedRuntime(test)
	if _, err := fleetExecutor(sim.run).inventory(ctx); !errors.Is(err, context.Canceled) || len(sim.calls) != 0 {
		test.Fatal("started runtime despite cancellation")
	}
}

func TestExecutorWindowsAndFactoryGuards(test *testing.T) {
	for _, fault := range []struct{ key, from, to string }{
		{"maintenance pool-inspect", `"role":"active"`, `"role":"draft"`},
		{"maintenance pool-inspect", `firmware-registered`, `deployment-needed`},
		{"maintenance pool-inspect", `"defaultSlot":"V1"`, `"defaultSlot":"V0"`},
		{"maintenance pool-inspect", `"bootDeploymentReserved":true`, `"bootDeploymentReserved":false`},
		{"desktop-status --system-id main", `"draft":false`, `"draft":true`},
		{"desktop-status --system-id main", `"ready":true`, `"ready":false`},
		{"desktop-status --system-id main", `"ready":true`, `"ready":true,"repair":{"phase":"scheduled"}`},
	} {
		sim := newSimulatedRuntime(test)
		sim.results[fault.key] = strings.ReplaceAll(sim.results[fault.key], fault.from, fault.to)
		target := fleet.Payload{InstanceID: execWin, Mode: "restore", Revision: "V1 r3"}
		if strings.HasPrefix(fault.key, "desktop") {
			target.InstanceID, target.Revision = "main", "V1 r4"
		}
		if err := fleetExecutor(sim.run).boot(test.Context(), target); err == nil || sim.starts() != 0 {
			test.Fatalf("unsafe Windows request: %+v", fault)
		}
	}
}

func TestExecutorFactoryRepairNotConfirmation(test *testing.T) {
	sim := newSimulatedRuntime(test)
	sim.results["desktop-start --system-id main"] = `{"systemId":"main","repair":{"phase":"scheduled"}}`
	err := fleetExecutor(sim.run).boot(test.Context(), fleet.Payload{InstanceID: "main", Mode: "restore", Revision: "V1 r4"})
	if err == nil || !strings.Contains(err.Error(), "修复") || sim.starts() != 1 {
		test.Fatal("scheduled repair must not count as requested system handoff")
	}
}

func TestExecutorFactoryPersistentRequiresMatchingHandoff(test *testing.T) {
	sim := newSimulatedRuntime(test)
	status := strings.Replace(sim.results["desktop-status --system-id main"], `"mode":"restore"`, `"mode":"keep"`, 1)
	sim.results["desktop-status --system-id main"] = strings.Replace(status, `"draft":false`, `"draft":false,"persistent":true`, 1)
	sim.results["desktop-start --system-id main"] = sim.results["desktop-status --system-id main"]
	target := fleet.Payload{InstanceID: "main", Mode: "persist", Revision: "V1 r4"}
	run := fleetExecutor(sim.run)
	if err := run.boot(test.Context(), target); err != nil || sim.starts() != 1 {
		test.Fatal("persistent instance blocked", err)
	}
	sim.results["desktop-start --system-id main"] = status
	if err := run.boot(test.Context(), target); !errors.Is(err, ErrBootUncertain) {
		test.Fatal("accepted old handoff without persistent state", err)
	}
}

func TestExecutorFactoryKeepNeverCreatesOrResumesDraft(test *testing.T) {
	for _, scenario := range []struct{ version, updates string }{
		{"V0", `{"version":"V0","draft":false}`},
		{"V1 r4", `{"version":"V1","previous":"V0","publishedRevision":4,"publishedReleaseId":"release4","draft":false}`},
		{"V1 r4", `{"version":"V1","previous":"V0","publishedRevision":4,"publishedReleaseId":"release4","draft":true}`},
		{"V0 r4", `{"version":"V0","previous":"V1","publishedRevision":4,"publishedReleaseId":"release4","draft":false}`},
	} {
		sim := newSimulatedRuntime(test)
		sim.results["desktop-status --system-id main"] = `{"systemId":"main","ready":true,"mode":"keep","factoryBaseline":{"id":"factory-baseline"},"imageUpdates":` + scenario.updates + `}`
		run := fleetExecutor(sim.run)
		items, err := run.inventory(test.Context())
		if err != nil || len(items) != 3 || items[0].Revision != scenario.version || items[0].Mode != "persist" || !strings.Contains(items[0].BlockedReason, "草稿") {
			test.Fatalf("unsafe keep inventory: %+v %v", items, err)
		}
		err = run.boot(test.Context(), fleet.Payload{InstanceID: "main", Mode: "persist", Revision: scenario.version})
		if err == nil || errors.Is(err, ErrBootUncertain) || sim.starts() != 0 {
			test.Fatalf("keep: %v %v", err, sim.calls)
		}
	}
}

func TestExecutorRejectsMissingCapabilityAndUnexpectedCommands(test *testing.T) {
	sim := newSimulatedRuntime(test)
	run := fleetExecutor(sim.run)
	for _, operation := range []string{"pool-recover", "pool-p3-mode", "desktop-mode", "shutdown", "reboot", "sh"} {
		if err := run.call(test.Context(), operation, execLin, "restore", nil); err == nil || len(sim.calls) != 0 {
			test.Fatal("allowed unexpected command", operation)
		}
	}
	sim.results["maintenance status"] = strings.Replace(sim.results["maintenance status"], "pool-inspect", "other", 1)
	if err := run.boot(test.Context(), fleet.Payload{InstanceID: execWin, Mode: "restore", Revision: "V1 r3"}); err == nil || sim.starts() != 0 {
		test.Fatal("missing Windows inspection capability accepted")
	}
}

func TestExecutorNoInventedFactoryRevision(test *testing.T) {
	sim := newSimulatedRuntime(test)
	sim.results["desktop-status --system-id main"] = `{"systemId":"main","mode":"keep","ready":true,"factoryBaseline":{"id":"factory-baseline"}}`
	systems, err := fleetExecutor(sim.run).inventory(test.Context())
	if err != nil || len(systems) != 3 || systems[0].Revision != "" || systems[0].Mode != "persist" {
		test.Fatalf("fixed restore point ID is not an image revision: %+v, %v", systems, err)
	}
	if err := fleetExecutor(sim.run).boot(test.Context(), fleet.Payload{InstanceID: "main", Mode: "persist", Revision: "factory-baseline"}); err == nil || sim.starts() != 0 {
		test.Fatal("old desktop started without revision proof")
	}
}

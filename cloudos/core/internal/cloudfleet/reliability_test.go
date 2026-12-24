package cloudfleet

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

var (
	rootHash  = strings.Repeat("1", 64)
	childHash = strings.Repeat("2", 64)
	otherHash = strings.Repeat("3", 64)
)

func TestExecutorRuntimeEnvironment(test *testing.T) {
	for _, operation := range []string{"desktop-status", "desktop-start", "desktop-lan", "maintenance", "discover"} {
		command := fleetRuntimeCommand(test.Context(), []string{operation, "desktop-status"}, nil)
		if slices.Contains(command.Env, "CLOUDOS_FLEET_INVENTORY=1") != (operation == "desktop-status") {
			test.Fatal(operation, command.Env)
		}
	}
}

func TestExecutorFactoryFrozenBeforeLegacyReceipt(test *testing.T) {
	for _, drift := range []bool{false, true} {
		sim := newSimulatedRuntime(test)
		const status = "desktop-status --system-id main"
		sim.results["desktop-start --system-id main"] = sim.results[status]
		sim.results[status] = strings.Replace(sim.results[status], `"imageUpdates":{`, `"imageUpdates":{"lineageId":"factory","v0Sha256":"`+rootHash+`","contentSha256":"`+childHash+`",`, 1)
		run := fleetExecutor(sim.run)
		items, err := run.inventory(test.Context())
		if err != nil || len(items) != 3 || items[0].LineageID != "factory" || items[0].V0SHA256 != rootHash || items[0].ContentSHA256 != childHash {
			test.Fatalf("factory fingerprint: %+v %v", items, err)
		}
		sim.after = func(key string) {
			if drift && key == status {
				sim.results[key] = strings.Replace(sim.results[key], childHash, otherHash, 1)
			}
		}
		target := fleet.Payload{InstanceID: "main", Mode: "restore", Revision: "V1 r4", LineageID: "factory", V0SHA256: rootHash, ContentSHA256: childHash}
		err = run.boot(test.Context(), target)
		if drift && (err == nil || sim.starts() != 0) || !drift && (err != nil || sim.starts() != 1) {
			test.Fatalf("drift %t: %v %v", drift, err, sim.calls)
		}
	}
}

func TestInventoryLinuxFingerprintsAndV0History(test *testing.T) {
	for _, scenario := range []struct{ hasV1, revision string }{{"false", "V0"}, {"true", "V0 r1"}} {
		sim := newSimulatedRuntime(test)
		const layers = "maintenance pool-p3-layers"
		const pool = "maintenance pool-inventory"
		sim.results[pool] = strings.Replace(sim.results[pool], `"version":"V1 r7","defaultSlot":"V1"`, `"version":"V0 r1","defaultSlot":"V0"`, 1)
		sim.results[layers] = strings.NewReplacer(`"v1"`, `"v0"`, `"hasV1":true`, `"hasV1":`+scenario.hasV1, `"currentRevision":7`, `"currentRevision":1`, `"nextRevision":8`, `"nextRevision":2`, `{`, `{"lineageId":"linux","v0Sha256":"`+rootHash+`","contentSha256":"`+rootHash+`",`).Replace(sim.results[layers])
		run := fleetExecutor(sim.run)
		items, err := run.inventory(test.Context())
		if err != nil || len(items) != 3 || items[2].Revision != scenario.revision || items[2].LineageID != "linux" || items[2].V0SHA256 != rootHash || items[2].ContentSHA256 != rootHash {
			test.Fatalf("Linux V0: %+v %v", items, err)
		}
		target := fleet.Payload{InstanceID: execLin, Mode: "persist", Revision: scenario.revision, LineageID: "linux", V0SHA256: rootHash, ContentSHA256: otherHash}
		if run.boot(test.Context(), target) == nil || sim.starts() != 0 {
			test.Fatal("Linux accepted mismatched content")
		}
	}
}

func TestExecutorSubmissionErrorCodes(test *testing.T) {
	for _, code := range []string{"p3-not-submitted", "unknown"} {
		sim := newSimulatedRuntime(test)
		run := fleetExecutor(func(ctx context.Context, args []string, input []byte) ([]byte, error) {
			if slices.Contains(args, "pool-p3-start") {
				return []byte(`{"protocol":1,"command":"maintenance","ok":false,"error":{"code":"` + code + `","message":"sensitive"}}`), errors.New("exit")
			}
			return sim.run(ctx, args, input)
		})
		err := run.boot(test.Context(), fleet.Payload{InstanceID: execLin, Mode: "persist", Revision: "V1 r7"})
		if err == nil || errors.Is(err, ErrBootUncertain) != (code == "unknown") || strings.Contains(err.Error(), "sensitive") {
			test.Fatalf("code %s: %v", code, err)
		}
	}
}

func signedInventoryFixture(test *testing.T) *simulatedRuntime {
	sim := newSimulatedRuntime(test)
	sim.results["maintenance status"] = strings.Replace(sim.results["maintenance status"], `"pool-inventory"`, `"pool-inventory","pool-list"`, 1)
	for _, key := range []string{"maintenance pool-inventory", "maintenance pool-inspect"} {
		sim.results[key] = strings.Replace(sim.results[key], `"osType":"windows"`, `"osType":"windows","lineageId":"win-family","v0Sha256":"`+rootHash+`","bootDeploymentReserved":true`, 1)
	}
	detail := strings.Replace(sim.results["maintenance pool-inspect"], `"busy":false,"bootDeploymentReserved":true`, `"busy":false`, 1)
	detail = strings.Replace(detail, `"role":"v0"`, `"role":"v0","sha256":"`+rootHash+`"`, 1)
	detail = strings.Replace(detail, `"role":"v1"`, `"role":"v1","sha256":"`+childHash+`"`, 1)
	sim.results["maintenance pool-inspect"] = detail
	sim.results["maintenance pool-list"] = `{"schemaVersion":1,"systems":[` + strings.Replace(detail, "firmware-registered", "handoff-unverified", 1) + `]}`
	return sim
}

func TestInventoryWindowsUsesSelectedArtifact(test *testing.T) {
	for _, slot := range []string{"V0", "V1"} {
		sim := signedInventoryFixture(test)
		for _, key := range []string{"maintenance pool-list", "maintenance pool-inventory"} {
			sim.results[key] = strings.Replace(sim.results[key], `"defaultSlot":"V1"`, `"defaultSlot":"`+slot+`"`, 1)
		}
		got, err := fleetExecutor(sim.run).inventory(test.Context())
		if err != nil || len(got) != 3 {
			test.Fatalf("inventory missing: %+v %v", got, err)
		}
		want := childHash
		if slot == "V0" {
			want = rootHash
		}
		if got[1].LineageID != "win-family" || got[1].V0SHA256 != rootHash || got[1].ContentSHA256 != want || got[1].BlockedReason != "" {
			test.Errorf("wrong selected artifact: %+v", got[1])
		}
		if slices.Contains(sim.calls, "maintenance pool-inspect") || sim.starts() != 0 {
			test.Fatal("heartbeat must not preflight or start")
		}
	}
}

func TestExecutorWindowsRequiresMatchingInspection(test *testing.T) {
	for _, drift := range []bool{false, true} {
		sim := signedInventoryFixture(test)
		if drift {
			sim.results["maintenance pool-inspect"] = strings.Replace(sim.results["maintenance pool-inspect"], childHash, otherHash, 1)
		}
		target := fleet.Payload{InstanceID: execWin, Mode: "restore", Revision: "V1 r3", LineageID: "win-family", V0SHA256: rootHash, ContentSHA256: childHash}
		err := fleetExecutor(sim.run).boot(test.Context(), target)
		if drift && (err == nil || sim.starts() != 0) || !drift && (err != nil || sim.starts() != 1) {
			test.Fatalf("inspection drift %t: %v %v", drift, err, sim.calls)
		}
	}
}

func TestReceiptFailedFinalSaveKeepsClaim(test *testing.T) {
	agent := testService(test)
	agent.cfg.AllowBoot = true
	agent.state.TerminalID = 9
	job := task{ID: 10, TerminalID: 9, Type: "boot_system", Payload: `{"instance_id":"win01","mode":"restore","revision":"V1"}`}
	systems, _ := agent.systems(test.Context())
	calls := 0
	agent.boot = func(context.Context, fleet.Payload) error { calls++; return nil }
	agent.persist = func(next credentials) error {
		if calls != 0 {
			return errors.New("save failed")
		}
		return nil
	}
	if agent.process(test.Context(), []task{job}, systems) == nil || len(agent.state.Pending) != 1 || agent.state.Pending[0].Result.Status != "uncertain" {
		test.Fatal("failed write lost durable claim")
	}
	if err := agent.process(test.Context(), []task{job}, systems); err != nil || calls != 1 {
		test.Fatal("submission replayed")
	}
}

func TestInventoryPreservesBlockedRows(test *testing.T) {
	sim := signedInventoryFixture(test)
	sim.results["maintenance pool-p3-layers"] = strings.Replace(sim.results["maintenance pool-p3-layers"], `"conflictWithV1":false`, `"conflictWithV1":true`, 1)
	sim.results["maintenance pool-list"] = strings.Replace(sim.results["maintenance pool-list"], childHash, "invalid", 1)
	sim.results["desktop-status --system-id main"] = strings.Replace(sim.results["desktop-status --system-id main"], `"draft":false`, `"draft":true`, 1)
	got, err := fleetExecutor(sim.run).inventory(test.Context())
	if err != nil || len(got) != 3 || got[0].BlockedReason == "" || got[1].BlockedReason == "" || got[1].ContentSHA256 != "" || !strings.Contains(got[2].BlockedReason, "冲突") {
		test.Fatalf("missing blockers or invented fingerprint: %+v, %v", got, err)
	}
}

func TestFrozenFingerprintsRequiredOnlyWhenSpecified(test *testing.T) {
	item := fleet.System{ID: execWin, Mode: "restore", Revision: "V1 r3", LineageID: "win-family", V0SHA256: rootHash, ContentSHA256: childHash}
	legacy := fleet.Payload{InstanceID: item.ID, Mode: item.Mode, Revision: item.Revision}
	frozen := legacy
	frozen.LineageID, frozen.V0SHA256, frozen.ContentSHA256 = item.LineageID, item.V0SHA256, item.ContentSHA256
	for _, target := range []fleet.Payload{legacy, frozen} {
		if !matchesSystem([]fleet.System{item}, target) {
			test.Fatal("matching target refused")
		}
	}
	for _, mutate := range []func(*fleet.Payload){
		func(target *fleet.Payload) { target.LineageID = "another" },
		func(target *fleet.Payload) { target.V0SHA256 = otherHash },
		func(target *fleet.Payload) { target.ContentSHA256 = otherHash },
	} {
		target := frozen
		mutate(&target)
		sim := signedInventoryFixture(test)
		if matchesSystem([]fleet.System{item}, target) || fleetExecutor(sim.run).boot(test.Context(), target) == nil || sim.starts() != 0 {
			test.Error("mismatched frozen identity accepted")
		}
	}
	item.BlockedReason = "busy"
	if matchesSystem([]fleet.System{item}, legacy) {
		test.Fatal("legacy task bypassed local blocker")
	}
}

func TestReceiptUnknownSubmissionAndRestart(test *testing.T) {
	agent := testService(test)
	agent.cfg.AllowBoot = true
	agent.state.TerminalID = 9
	sim := signedInventoryFixture(test)
	sim.results["maintenance pool-win-start"] = `{"status":"wrong"}`
	agent.boot = fleetExecutor(sim.run).boot
	systems := []fleet.System{{ID: execWin, Revision: "V1 r3", Mode: "restore"}}
	job := task{ID: 32, TerminalID: 9, Type: "boot_system", Payload: `{"instance_id":"` + execWin + `","mode":"restore","revision":"V1 r3"}`}
	var saved []byte
	agent.persist = func(value credentials) error {
		saved, _ = json.Marshal(value)
		return nil
	}
	if err := agent.process(test.Context(), []task{job}, systems); err != nil {
		test.Fatal(err)
	}
	var restored credentials
	if json.Unmarshal(saved, &restored) != nil || len(restored.Pending) != 1 || restored.Pending[0].Result.Status != "uncertain" {
		test.Fatalf("ambiguous boot was finalized: %+v", restored.Pending)
	}
	agent.state = restored
	if err := agent.process(test.Context(), []task{job}, systems); err != nil || sim.starts() != 1 {
		test.Fatal("replayed uncertain boot")
	}
	agent.boot = func(context.Context, fleet.Payload) error { return errors.New("invalid preflight") }
	if result := agent.execute(test.Context(), job, systems); result.Status != "failed" {
		test.Fatal("known preflight failure classified as submitted")
	}
}

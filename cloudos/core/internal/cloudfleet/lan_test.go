package cloudfleet

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

const lanIdle = `{"role":"off","phase":"idle","interfaces":[{"name":"eth0","ip":"192.168.0.8"}],"peers":[],"offers":[]}`
const lanPin = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"

func lanFixture(test *testing.T) (*simulatedRuntime, lanAdapter, fleet.Payload) {
	sim := newSimulatedRuntime(test)
	sim.results["desktop-lan status"] = lanIdle
	sim.results["desktop-lan enter"] = `{"role":"sender","phase":"inspecting","message":"private","fingerprint":"` + lanPin + `"}`
	run := fleetExecutor(sim.run)
	target := fleet.Payload{InstanceID: "main", Revision: "V1 r4", Mode: "restore", Alias: "教学", LineageID: "family", V0SHA256: strings.Repeat("a", 64), ContentSHA256: strings.Repeat("b", 64)}
	inventory := func(ctx context.Context) ([]fleet.System, error) {
		items, err := run.inventory(ctx)
		for index := range items {
			items[index].LineageID, items[index].V0SHA256, items[index].ContentSHA256 = target.LineageID, target.V0SHA256, target.ContentSHA256
		}
		return items, err
	}
	return sim, lanAdapter{run: run, inventory: inventory}, target
}

func TestLANPrepareOnlyUsesStatusAndEnter(test *testing.T) {
	for _, role := range []string{"sender", "receiver"} {
		for _, linux := range []bool{false, true} {
			sim, adapter, target := lanFixture(test)
			want := `{"role":"` + role + `","interface":"eth0"`
			reply := `{"role":"` + role + `","phase":"inspecting","message":"private","fingerprint":"` + lanPin + `"`
			if linux {
				target.InstanceID, target.Revision, target.Mode = execLin, "V1 r7", "persist"
				want += `,"linuxInstance":"` + execLin + `"`
				reply += `,"linuxInstance":"` + execLin + `"`
			}
			sim.results["desktop-lan enter"] = reply + `}`
			sim.after = func(key string) {
				if key == "desktop-lan enter" {
					sim.results["desktop-lan status"] = reply + `}`
				}
			}
			message, err := adapter.prepare(test.Context(), role, target)
			if err != nil || !strings.Contains(message, "核验") || strings.Contains(message, "private") {
				test.Fatal(message, err)
			}
			var commands []string
			for index, call := range sim.calls {
				if strings.HasPrefix(call, "desktop-lan ") {
					commands = append(commands, call+" "+sim.inputs[index])
				}
			}
			if !slices.Equal(commands, []string{"desktop-lan status {}", "desktop-lan enter " + want + "}", "desktop-lan status {}"}) || sim.starts() != 0 {
				test.Fatal(sim.calls, commands)
			}
		}
	}
}

func TestLANRejectBeforeEntering(test *testing.T) {
	for _, fault := range []string{"live", "busy", "multiple", "public", "bad-nic", "imported-windows", "draft", "changed", "mode", "revision", "alias", "extra", "role", "missing"} {
		test.Run(fault, func(test *testing.T) {
			sim, adapter, target := lanFixture(test)
			role := "receiver"
			switch fault {
			case "live":
				sim.results["maintenance status"] = `{"environment":"live","capabilities":[]}`
			case "busy":
				sim.results["desktop-lan status"] = strings.Replace(lanIdle, "off", "sender", 1)
			case "multiple":
				sim.results["desktop-lan status"] = strings.Replace(lanIdle, `"interfaces":[`, `"interfaces":[{"name":"eth1","ip":"10.0.0.2"},`, 1)
			case "public":
				sim.results["desktop-lan status"] = strings.Replace(lanIdle, "192.168.0.8", "203.0.113.1", 1)
			case "bad-nic":
				sim.results["desktop-lan status"] = strings.Replace(lanIdle, "eth0", "../../eth0", 1)
			case "imported-windows":
				target.InstanceID, target.Revision = execWin, "V1 r3"
			case "draft":
				sim.results["desktop-status --system-id main"] = strings.Replace(sim.results["desktop-status --system-id main"], `"draft":false`, `"draft":true`, 1)
			case "changed":
				sim.after = func(key string) {
					if key == "desktop-lan status" {
						sim.results["desktop-status --system-id main"] = strings.Replace(sim.results["desktop-status --system-id main"], `"publishedRevision":4`, `"publishedRevision":5`, 1)
					}
				}
			case "mode":
				target.Mode = "persist"
			case "revision":
				target.Revision = "V1 r5"
			case "alias":
				target.Alias = ""
			case "extra":
				target.Message = "eth0"
			case "role":
				role = "accept"
			case "missing":
				target.InstanceID = "new"
			}
			if _, err := adapter.prepare(test.Context(), role, target); err == nil || slices.Contains(sim.calls, "desktop-lan enter") {
				test.Fatal(sim.calls, err)
			}
		})
	}
}

func TestLANStatusRedactsAndNeverMutates(test *testing.T) {
	sim, adapter, _ := lanFixture(test)
	sim.results["desktop-lan status"] = `{"role":"receiver","phase":"receiving","completedBytes":24,"totalBytes":48,"message":"private","fingerprint":"secret","offers":[{"ip":"10.0.0.1","sender":"private"}]}`
	got, err := adapter.status(test.Context())
	if err != nil || !strings.Contains(got, "50%") || strings.ContainsAny(got, ".abcdefghijklmnopqrstuvwxyz") || !slices.Equal(sim.calls, []string{"maintenance status", "desktop-lan status"}) {
		test.Fatal(sim.calls, got, err)
	}
}

func TestLANNoRetryOrCleanupOnUncertainEntry(test *testing.T) {
	for _, reply := range []string{`{"role":"receiver","phase":"ready"}`, `{"role":"sender","phase":"inspection-failed","message":"secret"}`, `{"role":"sender","phase":"ready","linuxInstance":"new"}`, `{"role":"sender","phase":"ready","revision":6}`, `{"phase":"ready","phase":"inspecting"}`} {
		sim, adapter, target := lanFixture(test)
		sim.results["desktop-lan enter"] = reply
		message, err := adapter.prepare(test.Context(), "sender", target)
		if !errors.Is(err, ErrLANUncertain) || strings.Contains(message+err.Error(), "secret") || strings.Count(strings.Join(sim.calls, " "), "desktop-lan enter") != 1 || sim.calls[len(sim.calls)-1] != "desktop-lan enter" {
			test.Fatal(sim.calls, message, err)
		}
	}
	sim, adapter, target := lanFixture(test)
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := adapter.prepare(ctx, "sender", target); !errors.Is(err, context.Canceled) || len(sim.calls) != 0 {
		test.Fatal(err, sim.calls)
	}
}

func TestLANFrozenFingerprintsAndSession(test *testing.T) {
	for _, role := range []string{"sender", "receiver"} {
		for _, change := range []func(*fleet.System){func(item *fleet.System) { item.LineageID = "different" }, func(item *fleet.System) { item.V0SHA256 = strings.Repeat("c", 64) }, func(item *fleet.System) { item.ContentSHA256 = "" }, func(item *fleet.System) { item.BlockedReason = "private" }} {
			sim, adapter, target := lanFixture(test)
			original := adapter.inventory
			adapter.inventory = func(ctx context.Context) ([]fleet.System, error) {
				items, err := original(ctx)
				change(&items[0])
				return items, err
			}
			if _, err := adapter.prepare(test.Context(), role, target); err == nil || errors.Is(err, ErrLANUncertain) || slices.Contains(sim.calls, "desktop-lan enter") {
				test.Fatal(role, err, sim.calls)
			}
		}
	}
	sim, adapter, target := lanFixture(test)
	sim.after = func(key string) {
		if key == "desktop-lan enter" {
			sim.results["desktop-lan status"] = strings.Replace(sim.results[key], lanPin, strings.Repeat("f", 64), 1)
		}
	}
	if _, err := adapter.prepare(test.Context(), "sender", target); !errors.Is(err, ErrLANUncertain) {
		test.Fatal("session change not detected", err)
	}
}

func TestLANIdleOnlyForVerifiedOffState(test *testing.T) {
	sim, adapter, _ := lanFixture(test)
	if summary, err := adapter.status(test.Context()); err != nil || summary != lanIdleSummary {
		test.Fatal(summary, err)
	}
	for _, bad := range []string{`{"role":"off","phase":"idle","linuxInstance":"new"}`, `{"role":"off","phase":"idle","offers":[{}]}`, `{"role":"off","phase":"idle","windowsFirstInstall":true}`, `{"role":"off","phase":"idle","fingerprint":"secret"}`, `{"role":"off","phase":"idle","totalBytes":1}`} {
		sim.results["desktop-lan status"] = bad
		if summary, err := adapter.status(test.Context()); err == nil || summary == lanIdleSummary {
			test.Fatal("accepted invalid idle", summary)
		}
	}
}

func TestLANMissingNativeEvidenceNeverEnters(test *testing.T) {
	for _, role := range []string{"sender", "receiver"} {
		for _, linux := range []bool{true, false} {
			sim, adapter, target := lanFixture(test)
			adapter.inventory = adapter.run.inventory
			if linux {
				target.InstanceID, target.Mode, target.Revision = execLin, "persist", "V1 r7"
			}
			target.LineageID, target.ContentSHA256, target.V0SHA256 = "", "", ""
			if _, err := adapter.prepare(test.Context(), role, target); err == nil || errors.Is(err, ErrLANUncertain) || slices.Contains(sim.calls, "desktop-lan enter") {
				test.Fatal(role, linux, err, sim.calls)
			}
		}
	}
}

func TestLANAfterSubmissionFailuresAreUncertain(test *testing.T) {
	for _, fault := range []string{"timeout", "readback", "revision", "malformed", "cancel", "invalid-progress"} {
		sim, adapter, target := lanFixture(test)
		ctx, cancel := context.WithCancel(test.Context())
		entered := false
		adapter.run = func(ctx context.Context, args []string, input []byte) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "desktop-lan enter":
				if entered {
					test.Fatal("repeated enter")
				}
				entered = true
				switch fault {
				case "timeout":
					return nil, context.DeadlineExceeded
				case "cancel":
					cancel()
				case "malformed":
					return []byte("secret"), nil
				}
			case "desktop-lan status":
				if entered {
					if fault == "readback" {
						return nil, errors.New("secret")
					}
					reply := `{"role":"sender","phase":"ready","revision":4,"fingerprint":"` + lanPin + `"}`
					if fault == "revision" {
						reply = strings.Replace(reply, `"revision":4`, `"revision":5`, 1)
					}
					if fault == "invalid-progress" {
						reply = strings.Replace(reply, `"revision":4`, `"revision":4,"completedBytes":-1`, 1)
					}
					sim.results["desktop-lan status"] = reply
				}
			}
			return sim.run(ctx, args, input)
		}
		_, err := adapter.prepare(ctx, "sender", target)
		cancel()
		if !entered || !errors.Is(err, ErrLANUncertain) || strings.Contains(err.Error(), "secret") {
			test.Fatal(fault, err)
		}
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	cloudruntime "clouddesktop/cloudos/core/internal/runtime"
)

func TestWindowsResolutionRequiresExactTarget(t *testing.T) {
	const id = "abcdef0123456789abcdef0123456789"
	args := map[string]json.RawMessage{"instanceId": json.RawMessage(`"` + id + `"`), "action": json.RawMessage(`"save"`), "revision": json.RawMessage(`0`), "slot": json.RawMessage(`"V0"`), "activeId": json.RawMessage(`"` + strings.Repeat("f", 64) + `"`)}
	request, err := parseWindowsResolution(args)
	if err != nil || request.InstanceID != id || request.Revision != 0 || request.Action != "save" || request.Slot != "V0" {
		t.Fatal(request, err)
	}
	for key, values := range map[string][]string{"action": {`"restore"`, `null`}, "revision": {`null`, `1`, `-1`, `"1"`, `1.5`, `9007199254740992`}, "activeId": {`"short"`, `null`}, "instanceId": {`"invalid"`}, "slot": {`"V1"`, `"v0"`}} {
		original := args[key]
		for _, invalid := range values {
			args[key] = json.RawMessage(invalid)
			if _, err := parseWindowsResolution(args); err == nil {
				t.Fatal(key, invalid)
			}
		}
		args[key] = original
	}
	args["action"], args["revision"] = json.RawMessage(`"discard"`), json.RawMessage(`2`)
	if _, err := parseWindowsResolution(args); err != nil {
		t.Fatal(err)
	}
	delete(args, "activeId")
	if _, err := parseWindowsResolution(args); err == nil {
		t.Fatal("unbound discard accepted")
	}
}

func TestWindowsInstanceStartOrderingAndOneShotGuard(t *testing.T) {
	const id = "abcdef0123456789abcdef0123456789"
	marker := p3Marker(filepath.Join(t.TempDir(), "win-submitted"))
	trace := ""
	ops := winStartOps{
		available: marker.available,
		claim:     marker.claim,
		check: func(_ context.Context, got string) (string, error) {
			if got != id {
				t.Fatal(got)
			}
			trace += "check "
			return "restore", nil
		},
		arm: func(_ context.Context, got, mode string, available, claim func() error) error {
			if got != id || mode != "restore" {
				t.Fatal(got, mode)
			}
			if err := available(); err != nil {
				return err
			}
			trace += "verify "
			if err := claim(); err != nil {
				return err
			}
			trace += "bootnext "
			return nil
		},
		reboot: func(context.Context) error {
			trace += "reboot "
			return nil
		},
	}

	if response, err := ops.run(t.Context(), "pool-win-check", map[string]json.RawMessage{"instanceId": json.RawMessage(`"` + id + `"`)}); err != nil || trace != "check " || response.(map[string]string)["defaultMode"] != "restore" {
		t.Fatalf("check failed: trace=%q err=%v", trace, err)
	}
	trace = ""
	if _, err := ops.run(t.Context(), "pool-win-start", map[string]json.RawMessage{"instanceId": json.RawMessage(`"` + id + `"`), "mode": json.RawMessage(`"restore"`)}); err != nil || trace != "verify bootnext reboot " {
		t.Fatalf("start failed: trace=%q err=%v", trace, err)
	}
	// Replay on the same boot MUST be blocked before verify!
	trace = ""
	_, replayErr := ops.run(t.Context(), "pool-win-start", map[string]json.RawMessage{"instanceId": json.RawMessage(`"` + id + `"`), "mode": json.RawMessage(`"restore"`)})
	var coded *cloudruntime.Error
	if replayErr == nil || trace != "" || errors.As(replayErr, &coded) {
		t.Fatalf("expected hard block on replay without retry code: trace=%q err=%v", trace, replayErr)
	}
}

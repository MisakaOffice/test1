package main

import (
	"context"
	"errors"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestPrewarmRequestParsing(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for input, want := range map[string]warmRequest{
		id + "\n":             {InstanceID: id},
		id + " restore\n":     {InstanceID: id, Mode: "restore"},
		id + " persist\n":     {InstanceID: id, Mode: "persist"},
		" " + id + " persist": {InstanceID: id, Mode: "persist"},
	} {
		if got := parseWarmRequest(input); got != want {
			t.Fatalf("parse %q = %#v, want %#v", input, got, want)
		}
	}
	for _, input := range []string{
		"", "short", id + " invalid", id + " restore extra",
		"00000000000000000000000000000000 restore",
	} {
		if got := parseWarmRequest(input); got != (warmRequest{}) {
			t.Fatalf("parse %q = %#v, want empty", input, got)
		}
	}
	if got := formatWarmRequest(warmRequest{InstanceID: id, Mode: "persist"}); got != id+" persist\n" {
		t.Fatalf("format = %q", got)
	}
	if got := formatWarmRequest(warmRequest{InstanceID: id}); got != id+"\n" {
		t.Fatalf("format wildcard = %q", got)
	}
}

func TestWarmRequestMatchesTarget(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	target := prewarmTarget{InstanceID: id, Mode: "persist"}
	if !warmRequestMatchesTarget(warmRequest{InstanceID: id}, target) {
		t.Fatal("wildcard mode should match target")
	}
	if !warmRequestMatchesTarget(warmRequest{InstanceID: id, Mode: "persist"}, target) {
		t.Fatal("matching mode should match target")
	}
	if warmRequestMatchesTarget(warmRequest{InstanceID: id, Mode: "restore"}, target) {
		t.Fatal("changed mode should invalidate target")
	}
	if warmRequestMatchesTarget(warmRequest{InstanceID: "abcdef0123456789abcdef0123456789", Mode: "persist"}, target) {
		t.Fatal("changed instance should invalidate target")
	}
}

func TestWarmTargetFromRequestSkipsInventoryWhenModeKnown(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	target, ok := warmTargetFromRequest(warmRequest{InstanceID: id, Mode: "persist"})
	if !ok || target.InstanceID != id || target.Mode != "persist" {
		t.Fatalf("target=%#v ok=%t", target, ok)
	}
	for _, request := range []warmRequest{
		{InstanceID: id},
		{InstanceID: id, Mode: "keep"},
		{Mode: "restore"},
	} {
		if target, ok := warmTargetFromRequest(request); ok {
			t.Fatalf("request=%#v produced unexpected target %#v", request, target)
		}
	}
}

func TestWarmInventoryTargetPrefersDefaultAndRequiresReadyInstance(t *testing.T) {
	windows := func(id, mode string, ready bool) systemcatalog.System {
		row := systemcatalog.System{
			Instance: systemcatalog.Instance{
				InstanceID: id, OSType: "windows", BootDeploymentReserved: true, DefaultMode: mode,
			},
			BootState: "handoff-unverified",
		}
		if !ready {
			row.Activity = systemcatalog.ActivityPendingBoot
		}
		return row
	}
	const first = "0123456789abcdef0123456789abcdef"
	const second = "abcdef0123456789abcdef0123456789"
	snapshot := systemcatalog.Snapshot{
		DefaultInstanceID: second,
		Systems:           []systemcatalog.System{windows(first, "restore", true), windows(second, "persist", true)},
	}
	target, ok := warmInventoryTarget(snapshot)
	if !ok || target.InstanceID != second || target.Mode != "persist" {
		t.Fatalf("default target = %#v ok=%t", target, ok)
	}
	snapshot.DefaultInstanceID = ""
	target, ok = warmInventoryTarget(snapshot)
	if !ok || target.InstanceID != first || target.Mode != "restore" {
		t.Fatalf("fallback target = %#v ok=%t", target, ok)
	}
	snapshot.Systems[0] = windows(first, "restore", false)
	target, ok = warmInventoryTarget(snapshot)
	if !ok || target.InstanceID != second {
		t.Fatalf("skip busy target = %#v ok=%t", target, ok)
	}
	snapshot.PendingOperation = &systemcatalog.Operation{Kind: "delete", InstanceID: first}
	if target, ok := warmInventoryTarget(snapshot); ok {
		t.Fatalf("pending operation should disable prewarm: %#v", target)
	}
	snapshot.PendingOperation = nil
	snapshot.Systems = []systemcatalog.System{windows(first, "invalid", true)}
	if target, ok := warmInventoryTarget(snapshot); ok {
		t.Fatalf("invalid mode should disable prewarm: %#v", target)
	}
}

func TestDefaultPrewarmReconcilesBeforeWarming(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	var order []string
	snapshot := systemcatalog.Snapshot{Systems: []systemcatalog.System{{
		Instance: systemcatalog.Instance{
			InstanceID: id, OSType: "windows", BootDeploymentReserved: true, DefaultMode: "restore",
		},
		BootState: "handoff-unverified",
	}}}
	err := runDefaultPrewarm(context.Background(), defaultPrewarmFuncs{
		reconcile: func(context.Context) error {
			order = append(order, "reconcile")
			return nil
		},
		inventory: func(context.Context) (systemcatalog.Snapshot, error) {
			order = append(order, "inventory")
			return snapshot, nil
		},
		warm: func(_ context.Context, got prewarmTarget) error {
			order = append(order, "warm:"+got.InstanceID+":"+got.Mode)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"reconcile", "inventory", "warm:" + id + ":restore"}
	if len(order) != len(want) {
		t.Fatalf("order = %#v, want %#v", order, want)
	}
	for index := range want {
		if order[index] != want[index] {
			t.Fatalf("order = %#v, want %#v", order, want)
		}
	}
}

func TestDefaultPrewarmStopsOnReconcileFailure(t *testing.T) {
	called := false
	err := runDefaultPrewarm(context.Background(), defaultPrewarmFuncs{
		reconcile: func(context.Context) error { return errors.New("busy") },
		inventory: func(context.Context) (systemcatalog.Snapshot, error) {
			called = true
			return systemcatalog.Snapshot{}, nil
		},
		warm: func(context.Context, prewarmTarget) error {
			called = true
			return nil
		},
	})
	if err == nil || called {
		t.Fatalf("err = %v, called = %t", err, called)
	}
}

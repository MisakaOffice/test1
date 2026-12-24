package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFactoryDesktopModePersistsWithoutArmingBoot(t *testing.T) {
	ctx := context.Background()
	var calls []string
	controller := FactoryController{
		Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "registered-factory-profile",
		RunHelper: func(_ context.Context, verb string) error { calls = append(calls, verb); return nil },
		Reboot:    func(context.Context) error { calls = append(calls, "reboot"); return nil },
	}
	status, err := controller.Do(ctx, Request{Action: "desktop-status"})
	if err != nil || !status.Ready || status.Mode != "keep" || status.Baseline != "" ||
		status.FactoryBaseline == nil || status.FactoryBaseline.ID != FactoryBaselineID ||
		status.CanSnapshot || status.Snapshots == nil || len(status.Snapshots) != 0 {
		t.Fatalf("initial factory status: %+v, %v", status, err)
	}
	if entries, err := os.ReadDir(controller.Directory); err != nil || len(entries) != 0 {
		t.Fatalf("status created state: %v, %v", entries, err)
	}
	if _, err := controller.Do(ctx, Request{Action: "desktop-start"}); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: "restore", Snapshot: FactoryBaselineID}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"status", "keep", "reboot", "status"}) {
		t.Fatal(calls)
	}
	opened := controller
	status, err = opened.Do(ctx, Request{Action: "desktop-status"})
	if err != nil || !status.Ready || status.Mode != "restore" || status.Baseline != FactoryBaselineID || status.CanSnapshot {
		t.Fatalf("persisted factory status: %+v, %v", status, err)
	}
	calls = nil
	if _, err := opened.Do(ctx, Request{Action: "desktop-start"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"restore", "reboot"}) {
		t.Fatal(calls)
	}
	if _, err := opened.Do(ctx, Request{Action: "desktop-mode", Mode: "keep"}); err != nil {
		t.Fatal(err)
	}
	status, err = controller.Do(ctx, Request{Action: "desktop-status"})
	if err != nil || status.Mode != "keep" || status.Baseline != "" || status.FactoryBaseline == nil {
		t.Fatalf("keep policy not persisted: %+v, %v", status, err)
	}
}

func TestRebindFactoryPoliciesFollowsTheNewProfileBinding(t *testing.T) {
	controller := FactoryController{
		Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "registered-factory-profile",
		RunHelper: func(context.Context, string) error { return nil },
		Reboot:    func(context.Context) error { return nil },
	}
	ctx := context.Background()
	if _, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: "restore", Snapshot: FactoryBaselineID}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][3]string{{"", "a", "b"}, {controller.Directory, "", "b"}, {controller.Directory, "a", ""}, {controller.Directory, "same", "same"}} {
		if err := RebindFactoryPolicies(bad[0], "win10-ltsc", bad[1], bad[2]); err == nil {
			t.Fatalf("accepted rebind %v", bad)
		}
	}
	if err := RebindFactoryPolicies(controller.Directory, "win10-ltsc", "unrelated-binding", "compacted-profile"); err == nil {
		t.Fatal("rebind accepted a policy written under another binding")
	}
	if err := RebindFactoryPolicies(controller.Directory, "win10-ltsc", controller.Binding, "compacted-profile"); err != nil {
		t.Fatal(err)
	}
	if err := RebindFactoryPolicies(controller.Directory, "win10-ltsc", controller.Binding, "compacted-profile"); err != nil {
		t.Fatalf("restarting the same authenticated transition: %v", err)
	}
	if status, err := controller.Do(ctx, Request{Action: "desktop-status"}); err != nil || status.Ready || status.Reason == "" {
		t.Fatalf("old binding still reads the rebound policy: %+v, %v", status, err)
	}
	rebound := controller
	rebound.Binding = "compacted-profile"
	if status, err := rebound.Do(ctx, Request{Action: "desktop-status"}); err != nil || !status.Ready || status.Mode != "restore" {
		t.Fatalf("rebound policy lost its mode: %+v, %v", status, err)
	}
	if err := RebindFactoryPolicies(t.TempDir(), "win10-ltsc", "a", "b"); err != nil {
		t.Fatalf("empty state directory should rebind trivially: %v", err)
	}
}

func TestFactoryDesktopRefusesCreatesAndManualRollback(t *testing.T) {
	controller := FactoryController{
		Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "registered-factory-profile",
		RunHelper: func(context.Context, string) error { t.Fatal("unexpected helper call"); return nil },
		Reboot:    func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	for _, request := range []Request{
		{Action: "desktop-create", Name: "classroom"},
		{Action: "desktop-rollback", Snapshot: FactoryBaselineID},
		{Action: "desktop-rollback", Snapshot: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		{Action: "desktop-mode", Mode: "restore", Snapshot: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	} {
		if _, err := controller.Do(context.Background(), request); err == nil {
			t.Errorf("accepted unsupported factory request %+v", request)
		}
	}
}

func TestFactoryDesktopNeverRebootsAfterHelperFailure(t *testing.T) {
	for _, mode := range []string{"keep", "restore"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			handoffErr := errors.New("BootNext readback or unmount failed")
			var helperErr error
			var calls []string
			controller := FactoryController{
				Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "registered-factory-profile",
				RunHelper: func(_ context.Context, verb string) error { calls = append(calls, verb); return helperErr },
				Reboot:    func(context.Context) error { t.Fatal("reboot after helper failure"); return nil },
			}
			if mode == "restore" {
				if _, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: mode, Snapshot: FactoryBaselineID}); err != nil {
					t.Fatal(err)
				}
			}
			helperErr = handoffErr
			status, err := controller.Do(ctx, Request{Action: "desktop-status"})
			if err != nil || status.Ready || status.Mode != mode || status.FactoryBaseline == nil || status.Reason == "" {
				t.Fatalf("unavailable factory status: %+v, %v", status, err)
			}
			calls = nil
			if reply, err := controller.Do(ctx, Request{Action: "desktop-start"}); !errors.Is(err, handoffErr) || reply.Ready || !slices.Equal(calls, []string{mode}) {
				t.Fatalf("failed handoff: %+v, %v, %v", reply, err, calls)
			}
		})
	}
}

func TestFactoryDesktopInvalidOrReboundPolicyDoesNotDefaultToKeep(t *testing.T) {
	ctx := context.Background()
	controller := FactoryController{
		Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "registered-factory-profile",
		RunHelper: func(context.Context, string) error { return nil },
		Reboot:    func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	if _, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: "restore", Snapshot: FactoryBaselineID}); err != nil {
		t.Fatal(err)
	}
	controller.RunHelper = func(context.Context, string) error { t.Fatal("unexpected helper call"); return nil }
	rebound := controller
	rebound.Binding = "changed-factory-seal"
	if _, err := rebound.Do(ctx, Request{Action: "desktop-start"}); err == nil {
		t.Fatal("old boot policy accepted for a different seal")
	}
	entries, err := os.ReadDir(controller.Directory)
	if err != nil || len(entries) != 1 {
		t.Fatalf("policy entries: %v, %v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(controller.Directory, entries[0].Name()), []byte(`{"mode":"keep"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Do(ctx, Request{Action: "desktop-start"}); err == nil {
		t.Fatal("corrupt boot policy accepted")
	}
}

func TestFactoryDesktopCanBeListedButNotStartedWithInvalidPersistentState(t *testing.T) {
	ctx := context.Background()
	stateErr := errors.New("P3 mode store is not available")
	controller := FactoryController{
		SystemID: "win10-ltsc", Binding: "registered-factory-profile", StateError: stateErr,
		RunHelper: func(context.Context, string) error { t.Fatal("unexpected helper call"); return nil },
		Reboot:    func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	reply, err := controller.Do(ctx, Request{Action: "desktop-status"})
	if err != nil || reply.Ready || reply.CanSnapshot || reply.FactoryBaseline == nil || reply.Reason != stateErr.Error() {
		t.Fatalf("unavailable factory status: %+v, %v", reply, err)
	}
	if _, err := controller.Do(ctx, Request{Action: "desktop-start"}); !errors.Is(err, stateErr) {
		t.Fatalf("start did not report the state error: %v", err)
	}
}

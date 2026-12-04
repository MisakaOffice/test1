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

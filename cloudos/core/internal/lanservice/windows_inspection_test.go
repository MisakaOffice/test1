package lanservice

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

type delayedWindowsInspection struct {
	Backend
	result chan error
	exited chan struct{}
}

func (backend delayedWindowsInspection) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	defer close(backend.exited)
	select {
	case <-ctx.Done():
		return factorynative.DistributionState{}, ctx.Err()
	case err := <-backend.result:
		return factorynative.DistributionState{SystemID: "win10", V0Digest: "base"}, err
	}
}

func TestWindowsLANInspectionOutlivesEnterRequest(t *testing.T) {
	for _, scenario := range []struct{ role, outcome string }{
		{"sender", "ready"}, {"receiver", "ready"}, {"sender", "inspection-failed"}, {"receiver", "leave"},
	} {
		t.Run(scenario.role+"/"+scenario.outcome, func(t *testing.T) {
			backend := delayedWindowsInspection{result: make(chan error, 1), exited: make(chan struct{})}
			service := &Service{config: Config{
				Name:       "windows-entry",
				Backend:    backend,
				Interfaces: func() ([]lancontrol.Interface, error) { return []lancontrol.Interface{{IP: "127.0.0.1"}}, nil },
				Prefix:     func(string, netip.Addr) (netip.Prefix, error) { return netip.MustParsePrefix("127.0.0.0/8"), nil },
			}}
			defer service.Close()
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			request, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			view, err := service.Command(request, lancontrol.Request{Verb: "enter", Role: scenario.role})
			cancel()
			if err != nil || view.Phase != "inspecting" || !strings.Contains(view.Message, "Windows") {
				t.Fatal(view, err)
			}
			assertBlocked := func() {
				t.Helper()
				for _, verb := range []string{"discover", "send", "accept", "reference"} {
					if _, err := service.Command(ctx, lancontrol.Request{Verb: verb}); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
						t.Fatalf("%s not blocked: %v", verb, err)
					}
				}
			}
			assertBlocked()
			switch scenario.outcome {
			case "ready":
				backend.result <- nil
				waitModePhase(t, ctx, service.current, "ready")
			case "inspection-failed":
				failure := errors.New("version-3.vhdx digest mismatch")
				backend.result <- failure
				view = waitModePhase(t, ctx, service.current, scenario.outcome)
				if !strings.Contains(view.Message, failure.Error()) {
					t.Fatal(view)
				}
				assertBlocked()
			}
			view, err = service.Command(ctx, lancontrol.Request{Verb: "leave"})
			if err != nil || view.Role != "off" {
				t.Fatal(view, err)
			}
			select {
			case <-backend.exited:
			default:
				t.Fatal("inspection still active after leave")
			}
		})
	}
}

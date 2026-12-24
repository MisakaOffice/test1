package linuximage

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInstanceBootTrace(t *testing.T) {
	for _, policy := range []map[string]LayerMode{nil, {"alpha": Persist, "beta": Restore}, {"beta": Restore}, {"alpha": Persist}} {
		trace, err := bootTrace(policy)
		if err != nil {
			t.Fatal(err)
		}
		modes := map[string]LayerMode{"alpha": Restore, "beta": Persist}
		for instance, mode := range policy {
			modes[instance] = mode
		}
		stored := map[string]string{"alpha": "missing", "beta": "missing"}
		if len(trace) != 8 {
			t.Fatalf("want two seeds, four policy boots and two persistent probes; got %d", len(trace))
		}
		for index, boot := range trace {
			instance := []string{"alpha", "beta"}[index%2]
			mode := modes[instance]
			if index < 2 || index >= 6 {
				mode = Persist
			}
			previous := "missing"
			if mode == Persist {
				previous = stored[instance]
				stored[instance] = boot.Written
			}
			if boot.Mode != mode || boot.Instance != instance || boot.Previous != previous || !strings.HasPrefix(boot.Written, instance+"-") || boot.Written == previous {
				t.Fatalf("step %d: %+v; want %s %s previous=%s", index, boot, instance, mode, previous)
			}
			args, err := (bootConfig{Phase: "boot", Instance: instance, Mode: mode}).kernelArgs()
			if err != nil || !slices.Contains(strings.Fields(args), "qa.mode="+string(mode)) || !slices.Contains(strings.Fields(args), "qa.instance="+instance) {
				t.Fatalf("kernel args = %q, %v", args, err)
			}
		}
		if stored["alpha"] != "alpha-two" || stored["beta"] != "beta-two" {
			t.Fatalf("unexpected final audit markers: %v", stored)
		}
	}
}

func TestInvalidLayerSelectionRejectedBeforeSetup(t *testing.T) {
	for _, selection := range []bootConfig{{Instance: "../alpha", Mode: Persist}, {Instance: "beta", Mode: ""}, {Instance: "alpha", Mode: "persist qa.extra=x"}} {
		selection.Phase = "boot"
		if _, err := selection.kernelArgs(); err == nil {
			t.Fatalf("accepted %+v", selection)
		}
		out := filepath.Join(t.TempDir(), "fixture")
		_, err := Run(context.Background(), Config{Output: out, Userspace: "unused", Modules: "unused", Timeout: time.Minute, InstanceModes: map[string]LayerMode{selection.Instance: selection.Mode}})
		if err == nil || !strings.Contains(err.Error(), "layer selection") {
			t.Fatalf("expected invalid layer selection before locating QEMU: %v", err)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("unexpected output: %v", err)
		}
	}
}

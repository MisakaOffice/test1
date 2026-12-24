package main

import (
	"slices"
	"testing"
)

func TestSimulatedStages(t *testing.T) {
	disk := []StageProgress{
		{Stage: "preflight", Progress: 5},
		{Stage: "qcow2-verified", Progress: 20},
		{Stage: "vhdx-converting", Progress: 40},
		{Stage: "native-boot-required", Progress: 55, Status: "running"},
		{Stage: "child-ready", Progress: 70},
		{Stage: "restoring-child", Progress: 85},
		{Stage: "completed", Progress: 100, Status: "succeeded"},
	}
	for kind, want := range map[string][]StageProgress{
		"create_snapshot":       disk,
		"restore_snapshot":      disk,
		"apply_system_template": disk,
		"restore_system":        disk,
		"reboot": {
			{Stage: "preparing", Progress: 35},
			{Stage: "rebooting", Progress: 100, Status: "succeeded"},
		},
		"shutdown": {
			{Stage: "preparing", Progress: 35},
			{Stage: "shutting_down", Progress: 100, Status: "succeeded"},
		},
		"enter_cloudos": {
			{Stage: "preparing", Progress: 30},
			{Stage: "setting_next_boot", Progress: 70},
			{Stage: "entering_cloudos", Progress: 100, Status: "succeeded"},
		},
	} {
		if got := simulatedStages(kind); !slices.Equal(got, want) {
			t.Errorf("%s: got %+v, want %+v", kind, got, want)
		}
	}
}

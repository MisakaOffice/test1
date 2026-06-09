package agent

import "testing"

func TestStagesForTaskIncludesMaterializationFlowForSystemTemplate(t *testing.T) {
	stages := StagesForTask(Task{Type: "apply_system_template"})
	expected := []StageProgress{
		{Stage: "downloading", Progress: 20},
		{Stage: "verifying", Progress: 45},
		{Stage: "materializing", Progress: 75},
		{Stage: "repairing_boot", Progress: 90},
		{Stage: "rebooting", Progress: 100, Status: "succeeded"},
	}

	if len(stages) != len(expected) {
		t.Fatalf("expected %d stages, got %d: %+v", len(expected), len(stages), stages)
	}
	for i := range expected {
		if stages[i] != expected[i] {
			t.Fatalf("stage %d mismatch: expected %+v got %+v", i, expected[i], stages[i])
		}
	}
}

func TestStagesForTaskUsesSimpleFlowForReboot(t *testing.T) {
	stages := StagesForTask(Task{Type: "reboot"})
	expected := []StageProgress{
		{Stage: "preparing", Progress: 35},
		{Stage: "rebooting", Progress: 100, Status: "succeeded"},
	}

	if len(stages) != len(expected) {
		t.Fatalf("expected %d stages, got %d: %+v", len(expected), len(stages), stages)
	}
	for i := range expected {
		if stages[i] != expected[i] {
			t.Fatalf("stage %d mismatch: expected %+v got %+v", i, expected[i], stages[i])
		}
	}
}

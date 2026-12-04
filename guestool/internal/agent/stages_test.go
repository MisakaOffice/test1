package agent

import "testing"

func TestStagesForTaskIncludesMaterializationFlowForSystemTemplate(t *testing.T) {
	stages := StagesForTask(Task{Type: "apply_system_template"})
	expected := runtimeStages()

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

func TestStagesForTaskUsesShortFlowForShutdown(t *testing.T) {
	stages := StagesForTask(Task{Type: "shutdown"})
	expected := []StageProgress{
		{Stage: "preparing", Progress: 35},
		{Stage: "shutting_down", Progress: 100, Status: "succeeded"},
	}

	assertStages(t, stages, expected)
}

func TestStagesForTaskUsesShortFlowForEnterCloudOS(t *testing.T) {
	stages := StagesForTask(Task{Type: "enter_cloudos"})
	expected := []StageProgress{
		{Stage: "preparing", Progress: 30},
		{Stage: "setting_next_boot", Progress: 70},
		{Stage: "entering_cloudos", Progress: 100, Status: "succeeded"},
	}

	assertStages(t, stages, expected)
}

func TestStagesForTaskUsesMaterializationFlowForRestoreSystem(t *testing.T) {
	stages := StagesForTask(Task{Type: "restore_system"})
	expected := runtimeStages()

	assertStages(t, stages, expected)
}

func assertStages(t *testing.T, stages []StageProgress, expected []StageProgress) {
	t.Helper()
	if len(stages) != len(expected) {
		t.Fatalf("expected %d stages, got %d: %+v", len(expected), len(stages), stages)
	}
	for i := range expected {
		if stages[i] != expected[i] {
			t.Fatalf("stage %d mismatch: expected %+v got %+v", i, expected[i], stages[i])
		}
	}
}

func TestDecodeDiskTaskPayloads(t *testing.T) {
	tests := []struct {
		name string
		task Task
		want DiskTaskPayload
	}{
		{
			name: "create snapshot",
			task: Task{Type: "create_snapshot", PayloadJSON: `{"snapshot_id":"snap-002","parent_snapshot_id":"snap-001","image_path":"/tci/snapshots/snap-002.qcow2","base_vhdx":"/tci/base.vhdx","child_vhdx":"/tci/child.vhdx","child_empty_vhdx":"/tci/child-empty.vhdx","target_disk":{"path":"/dev/sdb","model":"VMware Virtual Disk","serial":"disk-2","size":536870912000}}`},
			want: DiskTaskPayload{SnapshotID: "snap-002", ParentSnapshotID: "snap-001", ImagePath: "/tci/snapshots/snap-002.qcow2", BaseVHDX: "/tci/base.vhdx", ChildVHDX: "/tci/child.vhdx", ChildEmptyVHDX: "/tci/child-empty.vhdx", TargetDisk: TargetDiskIdentity{Path: "/dev/sdb", Model: "VMware Virtual Disk", Serial: "disk-2", Size: 536870912000}, MaterializationMode: "disk"},
		},
		{
			name: "restore snapshot",
			task: Task{Type: "restore_snapshot", PayloadJSON: `{"snapshot_id":"snap-001","image_path":"/tci/snapshots/snap-001.qcow2","base_vhdx":"/tci/base.vhdx","child_vhdx":"/tci/child.vhdx","child_empty_vhdx":"/tci/child-empty.vhdx","target_disk":"/dev/sdb"}`},
			want: DiskTaskPayload{SnapshotID: "snap-001", ImagePath: "/tci/snapshots/snap-001.qcow2", BaseVHDX: "/tci/base.vhdx", ChildVHDX: "/tci/child.vhdx", ChildEmptyVHDX: "/tci/child-empty.vhdx", TargetDisk: TargetDiskIdentity{Path: "/dev/sdb"}, MaterializationMode: "disk"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeDiskTaskPayload(tt.task)
			if err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			if got != tt.want {
				t.Fatalf("payload mismatch: want %+v, got %+v", tt.want, got)
			}
		})
	}
}

func TestStagesForDiskTasksRequestCloudOSEntryWithoutClaimingCompletion(t *testing.T) {
	for _, taskType := range []string{"create_snapshot", "restore_snapshot", "apply_system_template", "restore_system"} {
		stages := StagesForTask(Task{Type: taskType})
		if len(stages) == 0 || stages[len(stages)-1].Stage != "completed" || stages[len(stages)-1].Status != "succeeded" {
			t.Fatalf("%s must end with runtime completion: %+v", taskType, stages)
		}
	}
}

func TestTaskProgressRequestCarriesExplicitError(t *testing.T) {
	progress := FailureProgress("restore_snapshot", "TARGET_DISK_NOT_CONFIRMED", "target disk confirmation does not match /dev/sdb")
	if progress.Status != "failed" || progress.Stage != "recoverable-failed" || progress.Progress != 100 {
		t.Fatalf("unexpected failure progress: %+v", progress)
	}
	if progress.ErrorCode != "TARGET_DISK_NOT_CONFIRMED" || progress.ErrorMessage == "" {
		t.Fatalf("failure details missing: %+v", progress)
	}
}

func TestStagesForDiskTasksUseGoRuntimeFlow(t *testing.T) {
	expected := runtimeStages()
	for _, taskType := range []string{"create_snapshot", "restore_snapshot", "apply_system_template", "restore_system"} {
		assertStages(t, StagesForTask(Task{Type: taskType}), expected)
	}
}

func runtimeStages() []StageProgress {
	return []StageProgress{
		{Stage: "preflight", Progress: 5},
		{Stage: "qcow2-verified", Progress: 20},
		{Stage: "vhdx-converting", Progress: 40},
		{Stage: "native-boot-required", Progress: 55, Status: "running"},
		{Stage: "child-ready", Progress: 70},
		{Stage: "restoring-child", Progress: 85},
		{Stage: "completed", Progress: 100, Status: "succeeded"},
	}
}

func TestDecodeDiskTaskPayloadRejectsMissingTargetDisk(t *testing.T) {
	_, err := DecodeDiskTaskPayload(Task{Type: "restore_snapshot", PayloadJSON: `{"snapshot_id":"snap-001"}`})
	if err == nil || err.Error() != "decode restore_snapshot payload: target_disk.path is required" {
		t.Fatalf("expected explicit target disk error, got %v", err)
	}
}

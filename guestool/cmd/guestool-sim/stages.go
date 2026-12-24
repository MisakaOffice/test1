package main

type StageProgress struct {
	Stage    string
	Progress int
	Status   string
}

func simulatedStages(taskType string) []StageProgress {
	switch taskType {
	case "create_snapshot", "restore_snapshot", "apply_system_template", "restore_system":
		return simulatedDiskStages()
	case "predownload_image", "capture_image":
		return []StageProgress{
			{Stage: "downloading", Progress: 35},
			{Stage: "verifying", Progress: 75},
			{Stage: "completed", Progress: 100, Status: "succeeded"},
		}
	case "reboot":
		return []StageProgress{
			{Stage: "preparing", Progress: 35},
			{Stage: "rebooting", Progress: 100, Status: "succeeded"},
		}
	case "shutdown":
		return []StageProgress{
			{Stage: "preparing", Progress: 35},
			{Stage: "shutting_down", Progress: 100, Status: "succeeded"},
		}
	case "enter_cloudos":
		return []StageProgress{
			{Stage: "preparing", Progress: 30},
			{Stage: "setting_next_boot", Progress: 70},
			{Stage: "entering_cloudos", Progress: 100, Status: "succeeded"},
		}
	default:
		return []StageProgress{
			{Stage: "preparing", Progress: 50},
			{Stage: "completed", Progress: 100, Status: "succeeded"},
		}
	}
}

func simulatedDiskStages() []StageProgress {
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

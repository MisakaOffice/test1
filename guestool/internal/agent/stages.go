package agent

func StagesForTask(task Task) []StageProgress {
	switch task.Type {
	case "apply_system_template", "restore_system":
		return []StageProgress{
			{Stage: "downloading", Progress: 20},
			{Stage: "verifying", Progress: 45},
			{Stage: "materializing", Progress: 75},
			{Stage: "repairing_boot", Progress: 90},
			{Stage: "rebooting", Progress: 100, Status: "succeeded"},
		}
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

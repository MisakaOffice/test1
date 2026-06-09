package tasks

type TaskStatus string

const (
	StatusPending   TaskStatus = "pending"
	StatusClaimed   TaskStatus = "claimed"
	StatusRunning   TaskStatus = "running"
	StatusSucceeded TaskStatus = "succeeded"
	StatusFailed    TaskStatus = "failed"
	StatusCancelled TaskStatus = "cancelled"
	StatusRetrying  TaskStatus = "retrying"
)

type TaskType string

const (
	TypeInstallCloudOS      TaskType = "install_cloudos"
	TypeRegisterTerminal   TaskType = "register_terminal"
	TypeCaptureImage       TaskType = "capture_image"
	TypePredownloadImage   TaskType = "predownload_image"
	TypeApplySystemTemplate TaskType = "apply_system_template"
	TypeRestoreSystem      TaskType = "restore_system"
	TypeReboot             TaskType = "reboot"
	TypeShutdown           TaskType = "shutdown"
	TypeEnterCloudOS       TaskType = "enter_cloudos"
	TypeCollectLogs        TaskType = "collect_logs"
)

func CanTransition(from, to TaskStatus) bool {
	allowed := map[TaskStatus][]TaskStatus{
		StatusPending:  {StatusClaimed},
		StatusClaimed:  {StatusRunning},
		StatusRunning:  {StatusSucceeded, StatusFailed, StatusCancelled},
		StatusFailed:   {StatusRetrying},
		StatusRetrying: {StatusClaimed},
	}

	for _, status := range allowed[from] {
		if status == to {
			return true
		}
	}
	return false
}

func IsKnownType(taskType TaskType) bool {
	switch taskType {
	case TypeInstallCloudOS,
		TypeRegisterTerminal,
		TypeCaptureImage,
		TypePredownloadImage,
		TypeApplySystemTemplate,
		TypeRestoreSystem,
		TypeReboot,
		TypeShutdown,
		TypeEnterCloudOS,
		TypeCollectLogs:
		return true
	default:
		return false
	}
}

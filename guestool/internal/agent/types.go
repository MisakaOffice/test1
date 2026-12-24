package agent

import (
	"fmt"

	"clouddesktop/shared/fleet"
)

type RegisterRequest struct {
	InstanceID      string          `json:"instance_id"`
	CurrentSystem   string          `json:"current_system"`
	EnrollmentToken string          `json:"enrollment_token,omitempty"`
	Inventory       fleet.Inventory `json:"inventory"`
	Name            string          `json:"name"`
	MAC             string          `json:"mac"`
	IP              string          `json:"ip"`
	Hostname        string          `json:"hostname"`
	BootMode        string          `json:"boot_mode"`
	AgentMode       string          `json:"agent_mode"`
	CPU             string          `json:"cpu"`
	Memory          int64           `json:"memory"`
	DiskSize        int64           `json:"disk_size"`
}

type RegisterResponse struct {
	TerminalID int64  `json:"terminal_id"`
	Token      string `json:"terminal_token"`
}

type HeartbeatRequest struct {
	InstanceID    string          `json:"instance_id"`
	BootID        string          `json:"boot_id"`
	Capabilities  []string        `json:"capabilities"`
	Handoff       string          `json:"handoff,omitempty"`
	Inventory     fleet.Inventory `json:"inventory"`
	Metrics       fleet.Metrics   `json:"metrics"`
	Status        string          `json:"status"`
	IP            string          `json:"ip"`
	CurrentSystem string          `json:"current_system"`
}

type heartbeatResponse struct {
	TaskWait   bool    `json:"task_wait"`
	Handoff    string  `json:"handoff"`
	TerminalID int64   `json:"terminal_id"`
	Name       string  `json:"name"`
	Group      *string `json:"group"`
}

type Task struct {
	TerminalID  int64  `json:"terminal_id,omitempty"`
	ID          int64  `json:"id"`
	Type        string `json:"type"`
	PayloadJSON string `json:"payload_json"`
}

type TaskProgressRequest struct {
	Status       string `json:"status"`
	Progress     int    `json:"progress"`
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

func FailureProgress(taskType, errorCode, errorMessage string) TaskProgressRequest {
	return TaskProgressRequest{
		Status:       "failed",
		Progress:     0,
		Stage:        "rejected",
		Message:      fmt.Sprintf("%s failed: %s", taskType, errorMessage),
		ErrorCode:    errorCode,
		ErrorMessage: errorMessage,
	}
}

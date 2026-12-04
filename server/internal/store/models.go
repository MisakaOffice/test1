package store

import "time"

type AdminUser struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	PasswordHash string     `json:"-"`
	CreatedAt    time.Time  `json:"created_at"`
	LastLoginAt  *time.Time `json:"last_login_at,omitempty"`
}

type Terminal struct {
	ID                    int64     `json:"id"`
	Name                  string    `json:"name"`
	MAC                   string    `json:"mac"`
	IP                    string    `json:"ip"`
	Hostname              string    `json:"hostname"`
	BootMode              string    `json:"boot_mode"`
	AgentMode             string    `json:"agent_mode"`
	CPU                   string    `json:"cpu"`
	Memory                int64     `json:"memory"`
	DiskSize              int64     `json:"disk_size"`
	CurrentTemplateID     *int64    `json:"current_template_id,omitempty"`
	CurrentImageVersionID *int64    `json:"current_image_version_id,omitempty"`
	Status                string    `json:"status"`
	Token                 string    `json:"-"`
	LastSeenAt            time.Time `json:"last_seen_at"`
	CreatedAt             time.Time `json:"created_at"`
}

type Image struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	OSType      string    `json:"os_type"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

type ImageVersion struct {
	ID                    int64     `json:"id"`
	ImageID               int64     `json:"image_id"`
	Version               string    `json:"version"`
	Format                string    `json:"format"`
	FilePath              string    `json:"file_path"`
	VirtualSize           int64     `json:"virtual_size"`
	ActualSize            int64     `json:"actual_size"`
	SHA256                string    `json:"sha256"`
	BootModes             string    `json:"boot_modes"`
	PartitionTable        string    `json:"partition_table"`
	Status                string    `json:"status"`
	CreatedFromTerminalID *int64    `json:"created_from_terminal_id,omitempty"`
	CreatedAt             time.Time `json:"created_at"`
}

type Snapshot struct {
	ID                    int64     `json:"id"`
	ImageID               *int64    `json:"image_id,omitempty"`
	ParentSnapshotID      *int64    `json:"parent_snapshot_id,omitempty"`
	Name                  string    `json:"name"`
	Description           string    `json:"description"`
	FilePath              string    `json:"file_path"`
	BackingFile           string    `json:"backing_file"`
	VirtualSize           int64     `json:"virtual_size"`
	ActualSize            int64     `json:"actual_size"`
	SHA256                string    `json:"sha256"`
	BootMode              string    `json:"boot_mode"`
	PartitionTable        string    `json:"partition_table"`
	Status                string    `json:"status"`
	CreatedFromTerminalID *int64    `json:"created_from_terminal_id,omitempty"`
	ChildrenCount         int       `json:"children_count"`
	CreatedAt             time.Time `json:"created_at"`
}

type SystemTemplate struct {
	ID                 int64     `json:"id"`
	Name               string    `json:"name"`
	OSType             string    `json:"os_type"`
	ImageVersionID     int64     `json:"image_version_id"`
	RequiredBootMode   string    `json:"required_boot_mode"`
	MinMemory          int64     `json:"min_memory"`
	MinDisk            int64     `json:"min_disk"`
	RequiresTPM        bool      `json:"requires_tpm"`
	RequiresSecureBoot bool      `json:"requires_secure_boot"`
	Description        string    `json:"description"`
	CreatedAt          time.Time `json:"created_at"`
}

type Task struct {
	ID          int64     `json:"id"`
	Type        string    `json:"type"`
	Status      string    `json:"status"`
	TargetScope string    `json:"target_scope"`
	PayloadJSON string    `json:"payload_json"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type TaskTarget struct {
	ID           int64     `json:"id"`
	TaskID       int64     `json:"task_id"`
	TerminalID   int64     `json:"terminal_id"`
	TerminalName string    `json:"terminal_name"`
	TerminalIP   string    `json:"terminal_ip"`
	Type         string    `json:"type"`
	Status       string    `json:"status"`
	Progress     int       `json:"progress"`
	Stage        string    `json:"stage"`
	ErrorCode    string    `json:"error_code"`
	ErrorMessage string    `json:"error_message"`
	PayloadJSON  string    `json:"payload_json"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type CreateSnapshotInput struct {
	ImageID               int64  `json:"image_id"`
	ParentSnapshotID      *int64 `json:"parent_snapshot_id"`
	Name                  string `json:"name"`
	Description           string `json:"description"`
	FilePath              string `json:"file_path"`
	BackingFile           string `json:"backing_file"`
	VirtualSize           int64  `json:"virtual_size"`
	ActualSize            int64  `json:"actual_size"`
	SHA256                string `json:"sha256"`
	BootMode              string `json:"boot_mode"`
	PartitionTable        string `json:"partition_table"`
	CreatedFromTerminalID *int64 `json:"created_from_terminal_id"`
}

type Dashboard struct {
	OnlineTerminals int `json:"online_terminals"`
	RunningTasks    int `json:"running_tasks"`
	FailedTasks     int `json:"failed_tasks"`
	ImageCount      int `json:"image_count"`
}

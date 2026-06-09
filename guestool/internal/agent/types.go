package agent

type RegisterRequest struct {
	Name      string `json:"name"`
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Hostname  string `json:"hostname"`
	BootMode  string `json:"boot_mode"`
	AgentMode string `json:"agent_mode"`
	CPU       string `json:"cpu"`
	Memory    int64  `json:"memory"`
	DiskSize  int64  `json:"disk_size"`
}

type RegisterResponse struct {
	TerminalID int64  `json:"terminal_id"`
	Token      string `json:"terminal_token"`
}

type HeartbeatRequest struct {
	Status        string `json:"status"`
	IP            string `json:"ip"`
	CurrentSystem string `json:"current_system"`
}

type Task struct {
	ID          int64  `json:"id"`
	TargetID    int64  `json:"target_id"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	Progress    int    `json:"progress"`
	Stage       string `json:"stage"`
	PayloadJSON string `json:"payload_json"`
}

type StageProgress struct {
	Stage    string
	Progress int
	Status   string
}

type TaskProgressRequest struct {
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Stage    string `json:"stage"`
	Message  string `json:"message"`
}

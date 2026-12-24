package fleet

import "time"

type Inventory struct {
	Hostname         string `json:"hostname"`
	IP               string `json:"ip"`
	MAC              string `json:"mac"`
	OS               string `json:"os"`
	Version          string `json:"version"`
	AgentVersion     string `json:"agent_version"`
	CloudOSVersion   string `json:"cloudos_version,omitempty"`
	DeviceType       string `json:"device_type,omitempty"`
	IPMode           string `json:"ip_mode,omitempty"`
	PublicConnection string `json:"public_connection,omitempty"`
	CPU              string `json:"cpu"`
	Cores            int    `json:"cores"`
	MemoryBytes      uint64 `json:"memory_bytes"`
	DiskBytes        uint64 `json:"disk_bytes"`
	GPU              string `json:"gpu"`
	Board            string `json:"board"`
	Resolution       string `json:"resolution"`
}

type Metrics struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryPercent float64 `json:"memory_percent"`
	DiskPercent   float64 `json:"disk_percent"`
	DiskFreeBytes uint64  `json:"disk_free_bytes"`
	RXBytesPerSec uint64  `json:"rx_bytes_per_sec"`
	TXBytesPerSec uint64  `json:"tx_bytes_per_sec"`
	UptimeSeconds uint64  `json:"uptime_seconds"`
	LoggedIn      bool    `json:"logged_in"`
}

type Terminal struct {
	LANStatus    string    `json:"lan_status,omitempty"`
	InstanceID   string    `json:"instance_id,omitempty"`
	Capabilities []string  `json:"capabilities,omitempty"`
	Systems      []System  `json:"systems"`
	Bindings     []Binding `json:"bindings,omitempty"`
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	Group        string    `json:"group"`
	Online       bool      `json:"online"`
	LastSeen     time.Time `json:"last_seen"`
	Inventory    Inventory `json:"inventory"`
	Metrics      Metrics   `json:"metrics"`
}

type System struct {
	LANEligible   bool   `json:"lan_eligible,omitempty"`
	LineageID     string `json:"lineage_id,omitempty"`
	V0SHA256      string `json:"v0_sha256,omitempty"`
	ContentSHA256 string `json:"content_sha256,omitempty"`
	BlockedReason string `json:"blocked_reason,omitempty"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	OS            string `json:"os"`
	Alias         string `json:"alias"`
	Mode          string `json:"mode,omitempty"`
	Revision      string `json:"revision,omitempty"`
}

type Binding struct {
	InstanceID string `json:"instance_id"`
	OS         string `json:"os"`
}

type PairRequest struct {
	ID         int64  `json:"id"`
	InstanceID string `json:"instance_id"`
	OS         string `json:"os"`
}

type PairCode struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

const FastPowerSeconds = 3

type Payload struct {
	LineageID     string `json:"lineage_id,omitempty"`
	V0SHA256      string `json:"v0_sha256,omitempty"`
	ContentSHA256 string `json:"content_sha256,omitempty"`
	InstanceID    string `json:"instance_id,omitempty"`
	Alias         string `json:"alias,omitempty"`
	Mode          string `json:"mode,omitempty"`
	Revision      string `json:"revision,omitempty"`
	Message       string `json:"message,omitempty"`
	DelaySeconds  int    `json:"delay_seconds,omitempty"`
}

type Task struct {
	Batch      string    `json:"batch,omitempty"`
	ID         int64     `json:"id"`
	TerminalID int64     `json:"terminal_id"`
	Type       string    `json:"type"`
	Payload    Payload   `json:"payload"`
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	Progress   int       `json:"progress"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Command struct {
	IDs     []int64 `json:"ids"`
	Type    string  `json:"type"`
	Payload Payload `json:"payload"`
}

type Edit struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Group  string `json:"group"`
	Remove bool   `json:"remove"`
}

type Audit struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Detail string    `json:"detail"`
}

type PendingDevice struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IP         string `json:"ip"`
	MAC        string `json:"mac"`
	OS         string `json:"os"`
	InstanceID string `json:"instance_id"`
}

type Snapshot struct {
	Pending        []PendingDevice `json:"pending,omitempty"`
	DiscoveryError string          `json:"discovery_error,omitempty"`
	Terminals      []Terminal      `json:"terminals"`
	Tasks          []Task          `json:"tasks"`
	Audit          []Audit         `json:"audit"`
}

type LocalStatus struct {
	Terminal   Terminal `json:"terminal"`
	ServerURL  string   `json:"server_url"`
	AllowPower bool     `json:"allow_power"`
	LastError  string   `json:"last_error"`
	Tasks      []Task   `json:"tasks"`
	Logs       []string `json:"logs"`
}

type Settings struct {
	ServerURL       string `json:"server_url"`
	EnrollmentToken string `json:"enrollment_token"`
	Name            string `json:"name"`
	AllowPower      bool   `json:"allow_power"`
}

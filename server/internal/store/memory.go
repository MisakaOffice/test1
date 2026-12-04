package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"clouddesktop/server/internal/auth"
)

type Store interface {
	FindAdminByUsername(username string) (AdminUser, bool)
	ListTerminals() []Terminal
	GetTerminal(id int64) (Terminal, bool)
	RegisterTerminal(input RegisterTerminalInput) (Terminal, error)
	FindTerminalByToken(token string) (Terminal, bool)
	UpdateHeartbeat(token string, input HeartbeatInput) (Terminal, error)
	CreateTask(taskType string, terminalIDs []int64, payload map[string]any) (int64, error)
	ListTasks() []TaskTarget
	ListTasksForToken(token string) ([]TaskTarget, error)
	UpdateTaskProgress(token string, taskID int64, input TaskProgressInput) error
	ListImages() []Image
	CreateImage(input CreateImageInput) (Image, error)
	PublishImage(id int64) (Image, error)
	ListImageVersions() []ImageVersion
	GetImageVersion(id int64) (ImageVersion, bool)
	ListSnapshots() []Snapshot
	GetSnapshot(id int64) (Snapshot, bool)
	CreateSnapshot(input CreateSnapshotInput) (Snapshot, error)
	PublishSnapshot(id int64) (Snapshot, error)
	ArchiveSnapshot(id int64) (Snapshot, error)
	RestoreSnapshot(id int64, terminalIDs []int64, targetDisk string, destructiveAcknowledged bool) (int64, error)
	ListSystemTemplates() []SystemTemplate
	CreateSystemTemplate(input CreateSystemTemplateInput) (SystemTemplate, error)
	GetSystemTemplate(id int64) (SystemTemplate, bool)
	Dashboard() Dashboard
	Settings() map[string]string
	UpdateSettings(map[string]string)
}

type RegisterTerminalInput struct {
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

type HeartbeatInput struct {
	Status        string `json:"status"`
	IP            string `json:"ip"`
	CurrentSystem string `json:"current_system"`
}

type TaskProgressInput struct {
	Status       string `json:"status"`
	Progress     int    `json:"progress"`
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ErrorCode    string `json:"error_code"`
	ErrorMessage string `json:"error_message"`
}

type CreateImageInput struct {
	Name           string `json:"name"`
	OSType         string `json:"os_type"`
	Description    string `json:"description"`
	Version        string `json:"version"`
	Format         string `json:"format"`
	FilePath       string `json:"file_path"`
	VirtualSize    int64  `json:"virtual_size"`
	ActualSize     int64  `json:"actual_size"`
	SHA256         string `json:"sha256"`
	BootModes      string `json:"boot_modes"`
	PartitionTable string `json:"partition_table"`
}

type CreateSystemTemplateInput struct {
	Name               string `json:"name"`
	OSType             string `json:"os_type"`
	ImageVersionID     int64  `json:"image_version_id"`
	RequiredBootMode   string `json:"required_boot_mode"`
	MinMemory          int64  `json:"min_memory"`
	MinDisk            int64  `json:"min_disk"`
	RequiresTPM        bool   `json:"requires_tpm"`
	RequiresSecureBoot bool   `json:"requires_secure_boot"`
	Description        string `json:"description"`
}

type MemoryStore struct {
	mu              sync.Mutex
	nextID          int64
	admins          map[string]AdminUser
	terminals       map[int64]Terminal
	terminalByMAC   map[string]int64
	terminalByToken map[string]int64
	images          map[int64]Image
	imageVersions   map[int64]ImageVersion
	snapshots       map[int64]Snapshot
	templates       map[int64]SystemTemplate
	tasks           map[int64]Task
	taskTargets     map[int64]TaskTarget
	settings        map[string]string
}

func NewMemoryStore() *MemoryStore {
	passwordHash, _ := auth.HashPassword("admin123")
	now := time.Now().UTC()
	return &MemoryStore{
		nextID: 1,
		admins: map[string]AdminUser{
			"admin": {
				ID:           1,
				Username:     "admin",
				PasswordHash: passwordHash,
				CreatedAt:    now,
			},
		},
		terminals:       map[int64]Terminal{},
		terminalByMAC:   map[string]int64{},
		terminalByToken: map[string]int64{},
		images:          map[int64]Image{},
		imageVersions:   map[int64]ImageVersion{},
		snapshots:       map[int64]Snapshot{},
		templates:       map[int64]SystemTemplate{},
		tasks:           map[int64]Task{},
		taskTargets:     map[int64]TaskTarget{},
		settings: map[string]string{
			"listen_addr":          ":8080",
			"image_repository":     "data/images",
			"pxe_root":             "data/pxe",
			"download_concurrency": "8",
		},
	}
}

func (s *MemoryStore) FindAdminByUsername(username string) (AdminUser, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	admin, ok := s.admins[username]
	return admin, ok
}

func (s *MemoryStore) ListTerminals() []Terminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]Terminal, 0, len(s.terminals))
	for _, terminal := range s.terminals {
		result = append(result, terminal)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *MemoryStore) GetTerminal(id int64) (Terminal, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	terminal, ok := s.terminals[id]
	return terminal, ok
}

func (s *MemoryStore) RegisterTerminal(input RegisterTerminalInput) (Terminal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(input.MAC) == "" {
		return Terminal{}, errors.New("mac is required")
	}

	now := time.Now().UTC()
	if id, ok := s.terminalByMAC[strings.ToLower(input.MAC)]; ok {
		terminal := s.terminals[id]
		terminal.Name = input.Name
		terminal.IP = input.IP
		terminal.Hostname = input.Hostname
		terminal.BootMode = input.BootMode
		terminal.AgentMode = input.AgentMode
		terminal.CPU = input.CPU
		terminal.Memory = input.Memory
		terminal.DiskSize = input.DiskSize
		terminal.Status = statusForAgent(input.AgentMode)
		terminal.LastSeenAt = now
		s.terminals[id] = terminal
		return terminal, nil
	}

	id := s.allocID()
	token := randomToken()
	terminal := Terminal{
		ID:         id,
		Name:       fallback(input.Name, input.Hostname, input.MAC),
		MAC:        input.MAC,
		IP:         input.IP,
		Hostname:   input.Hostname,
		BootMode:   input.BootMode,
		AgentMode:  input.AgentMode,
		CPU:        input.CPU,
		Memory:     input.Memory,
		DiskSize:   input.DiskSize,
		Status:     statusForAgent(input.AgentMode),
		Token:      token,
		LastSeenAt: now,
		CreatedAt:  now,
	}
	s.terminals[id] = terminal
	s.terminalByMAC[strings.ToLower(input.MAC)] = id
	s.terminalByToken[token] = id
	return terminal, nil
}

func (s *MemoryStore) FindTerminalByToken(token string) (Terminal, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.terminalByToken[token]
	if !ok {
		return Terminal{}, false
	}
	terminal, ok := s.terminals[id]
	return terminal, ok
}

func (s *MemoryStore) UpdateHeartbeat(token string, input HeartbeatInput) (Terminal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.terminalByToken[token]
	if !ok {
		return Terminal{}, errors.New("terminal token not found")
	}
	terminal := s.terminals[id]
	if input.Status != "" {
		terminal.Status = input.Status
	}
	if input.IP != "" {
		terminal.IP = input.IP
	}
	terminal.LastSeenAt = time.Now().UTC()
	s.terminals[id] = terminal
	return terminal, nil
}

func (s *MemoryStore) CreateTask(taskType string, terminalIDs []int64, payload map[string]any) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(terminalIDs) == 0 {
		return 0, errors.New("at least one terminal is required")
	}
	now := time.Now().UTC()
	payloadBytes, _ := json.Marshal(payload)
	taskID := s.allocID()
	s.tasks[taskID] = Task{
		ID:          taskID,
		Type:        taskType,
		Status:      "pending",
		TargetScope: "selected",
		PayloadJSON: string(payloadBytes),
		CreatedBy:   "admin",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	for _, terminalID := range terminalIDs {
		targetID := s.allocID()
		s.taskTargets[targetID] = TaskTarget{
			ID:          targetID,
			TaskID:      taskID,
			TerminalID:  terminalID,
			Type:        taskType,
			Status:      "pending",
			Progress:    0,
			PayloadJSON: string(payloadBytes),
			UpdatedAt:   now,
		}
	}
	return taskID, nil
}

func (s *MemoryStore) ListTasks() []TaskTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]TaskTarget, 0, len(s.taskTargets))
	for _, target := range s.taskTargets {
		if terminal, ok := s.terminals[target.TerminalID]; ok {
			target.TerminalName = terminal.Name
			target.TerminalIP = terminal.IP
		}
		result = append(result, target)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *MemoryStore) ListTasksForToken(token string) ([]TaskTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	terminalID, ok := s.terminalByToken[token]
	if !ok {
		return nil, errors.New("terminal token not found")
	}
	now := time.Now().UTC()
	result := []TaskTarget{}
	for id, target := range s.taskTargets {
		if target.TerminalID != terminalID {
			continue
		}
		if target.Status == "pending" || target.Status == "retrying" {
			target.Status = "claimed"
			target.UpdatedAt = now
			s.taskTargets[id] = target
			result = append(result, target)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (s *MemoryStore) UpdateTaskProgress(token string, taskID int64, input TaskProgressInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	terminalID, ok := s.terminalByToken[token]
	if !ok {
		return errors.New("terminal token not found")
	}
	for id, target := range s.taskTargets {
		if target.TaskID == taskID && target.TerminalID == terminalID {
			if input.Status != "" {
				target.Status = input.Status
			}
			target.Progress = input.Progress
			target.Stage = input.Stage
			target.ErrorCode = input.ErrorCode
			target.ErrorMessage = fallback(input.ErrorMessage, input.Message)
			target.UpdatedAt = time.Now().UTC()
			s.taskTargets[id] = target
			return nil
		}
	}
	return errors.New("task target not found")
}

func (s *MemoryStore) ListImages() []Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]Image, 0, len(s.images))
	for _, image := range s.images {
		result = append(result, image)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *MemoryStore) CreateImage(input CreateImageInput) (Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	imageID := s.allocID()
	image := Image{
		ID:          imageID,
		Name:        input.Name,
		OSType:      input.OSType,
		Description: input.Description,
		CreatedAt:   now,
	}
	s.images[imageID] = image
	versionID := s.allocID()
	s.imageVersions[versionID] = ImageVersion{
		ID:             versionID,
		ImageID:        imageID,
		Version:        fallback(input.Version, "v1"),
		Format:         fallback(input.Format, "qcow2"),
		FilePath:       input.FilePath,
		VirtualSize:    input.VirtualSize,
		ActualSize:     input.ActualSize,
		SHA256:         input.SHA256,
		BootModes:      input.BootModes,
		PartitionTable: input.PartitionTable,
		Status:         "draft",
		CreatedAt:      now,
	}
	return image, nil
}

func (s *MemoryStore) PublishImage(id int64) (Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	image, ok := s.images[id]
	if !ok {
		return Image{}, errors.New("image not found")
	}
	for versionID, version := range s.imageVersions {
		if version.ImageID == id {
			version.Status = "published"
			s.imageVersions[versionID] = version
		}
	}
	return image, nil
}

func (s *MemoryStore) ListImageVersions() []ImageVersion {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]ImageVersion, 0, len(s.imageVersions))
	for _, version := range s.imageVersions {
		result = append(result, version)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *MemoryStore) GetImageVersion(id int64) (ImageVersion, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	version, ok := s.imageVersions[id]
	return version, ok
}

func (s *MemoryStore) ListSnapshots() []Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]Snapshot, 0, len(s.snapshots))
	for _, snapshot := range s.snapshots {
		snapshot.ChildrenCount = s.snapshotChildrenCount(snapshot.ID)
		result = append(result, snapshot)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *MemoryStore) GetSnapshot(id int64) (Snapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot, ok := s.snapshots[id]
	if ok {
		snapshot.ChildrenCount = s.snapshotChildrenCount(id)
	}
	return snapshot, ok
}

func (s *MemoryStore) CreateSnapshot(input CreateSnapshotInput) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := validateSnapshotInput(input); err != nil {
		return Snapshot{}, err
	}
	if input.ImageID != 0 {
		if _, ok := s.images[input.ImageID]; !ok {
			return Snapshot{}, errors.New("image not found")
		}
	}
	if input.CreatedFromTerminalID != nil {
		if _, ok := s.terminals[*input.CreatedFromTerminalID]; !ok {
			return Snapshot{}, errors.New("terminal not found")
		}
	}
	if input.ParentSnapshotID != nil {
		parent, ok := s.snapshots[*input.ParentSnapshotID]
		if !ok {
			return Snapshot{}, errors.New("snapshot parent not found")
		}
		if parent.Status == "archived" {
			return Snapshot{}, errors.New("snapshot parent is archived")
		}
		if input.ImageID != 0 && parent.ImageID != nil && *parent.ImageID != input.ImageID {
			return Snapshot{}, errors.New("snapshot parent belongs to a different image")
		}
		if input.BackingFile != "" && input.BackingFile != parent.FilePath {
			return Snapshot{}, errors.New("snapshot backing file does not match parent")
		}
	}
	now := time.Now().UTC()
	id := s.allocID()
	snapshot := snapshotFromInput(id, input, now)
	s.snapshots[id] = snapshot
	return snapshot, nil
}

func (s *MemoryStore) PublishSnapshot(id int64) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot, ok := s.snapshots[id]
	if !ok {
		return Snapshot{}, errors.New("snapshot not found")
	}
	if snapshot.Status == "archived" {
		return Snapshot{}, errors.New("snapshot is archived")
	}
	if snapshot.ParentSnapshotID != nil {
		if err := validateMemorySnapshotChain(s.snapshots, id, false); err != nil {
			return Snapshot{}, err
		}
	}
	snapshot.Status = "published"
	s.snapshots[id] = snapshot
	return snapshot, nil
}

func (s *MemoryStore) ArchiveSnapshot(id int64) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot, ok := s.snapshots[id]
	if !ok {
		return Snapshot{}, errors.New("snapshot not found")
	}
	if s.snapshotChildrenCount(id) > 0 {
		return Snapshot{}, errors.New("snapshot has children")
	}
	if snapshot.Status == "archived" {
		return Snapshot{}, errors.New("snapshot is already archived")
	}
	snapshot.Status = "archived"
	s.snapshots[id] = snapshot
	return snapshot, nil
}

func (s *MemoryStore) RestoreSnapshot(id int64, terminalIDs []int64, targetDisk string, destructiveAcknowledged bool) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(terminalIDs) == 0 {
		return 0, errors.New("at least one terminal is required")
	}
	if strings.TrimSpace(targetDisk) == "" {
		return 0, errors.New("target disk is required")
	}
	if !destructiveAcknowledged {
		return 0, errors.New("destructive acknowledgement is required")
	}
	if err := validateMemorySnapshotChain(s.snapshots, id, true); err != nil {
		return 0, err
	}
	for _, terminalID := range terminalIDs {
		if _, ok := s.terminals[terminalID]; !ok {
			return 0, errors.New("terminal not found")
		}
	}
	payload := map[string]any{
		"snapshot_id":              id,
		"terminal_ids":             terminalIDs,
		"target_disk":              targetDisk,
		"materialization_mode":     "disk",
		"destructive_acknowledged": true,
	}
	payloadBytes, _ := json.Marshal(payload)
	now := time.Now().UTC()
	taskID := s.allocID()
	s.tasks[taskID] = Task{ID: taskID, Type: "restore_snapshot", Status: "pending", TargetScope: "selected", PayloadJSON: string(payloadBytes), CreatedBy: "admin", CreatedAt: now, UpdatedAt: now}
	for _, terminalID := range terminalIDs {
		targetID := s.allocID()
		s.taskTargets[targetID] = TaskTarget{ID: targetID, TaskID: taskID, TerminalID: terminalID, Type: "restore_snapshot", Status: "pending", PayloadJSON: string(payloadBytes), UpdatedAt: now}
	}
	return taskID, nil
}

func (s *MemoryStore) snapshotChildrenCount(id int64) int {
	count := 0
	for _, snapshot := range s.snapshots {
		if snapshot.ParentSnapshotID != nil && *snapshot.ParentSnapshotID == id {
			count++
		}
	}
	return count
}

func validateSnapshotInput(input CreateSnapshotInput) error {
	if input.ImageID <= 0 {
		return errors.New("image id is required")
	}
	if strings.TrimSpace(input.Name) == "" {
		return errors.New("snapshot name is required")
	}
	if strings.TrimSpace(input.FilePath) == "" {
		return errors.New("snapshot file path is required")
	}
	if input.VirtualSize <= 0 || input.ActualSize < 0 || input.ActualSize > input.VirtualSize {
		return errors.New("invalid snapshot sizes")
	}
	if len(input.SHA256) != 64 || strings.Trim(input.SHA256, "0123456789abcdefABCDEF") != "" {
		return errors.New("sha256 must be a 64-character hexadecimal string")
	}
	if strings.ToUpper(strings.TrimSpace(input.BootMode)) != "UEFI" {
		return errors.New("boot mode must be UEFI")
	}
	if strings.ToUpper(strings.TrimSpace(input.PartitionTable)) != "GPT" {
		return errors.New("partition table must be GPT")
	}
	if input.CreatedFromTerminalID != nil && *input.CreatedFromTerminalID <= 0 {
		return errors.New("created from terminal id must be positive")
	}
	return nil
}

func snapshotFromInput(id int64, input CreateSnapshotInput, createdAt time.Time) Snapshot {
	imageID := input.ImageID
	return Snapshot{
		ID:                    id,
		ImageID:               &imageID,
		ParentSnapshotID:      input.ParentSnapshotID,
		Name:                  input.Name,
		Description:           input.Description,
		FilePath:              input.FilePath,
		BackingFile:           input.BackingFile,
		VirtualSize:           input.VirtualSize,
		ActualSize:            input.ActualSize,
		SHA256:                input.SHA256,
		BootMode:              "UEFI",
		PartitionTable:        "GPT",
		Status:                "draft",
		CreatedFromTerminalID: input.CreatedFromTerminalID,
		CreatedAt:             createdAt,
	}
}

func validateMemorySnapshotChain(snapshots map[int64]Snapshot, startID int64, requireTargetPublished bool) error {
	visited := map[int64]bool{}
	currentID := startID
	isTarget := true
	for currentID != 0 {
		if visited[currentID] {
			return errors.New("snapshot chain is invalid: cycle detected")
		}
		visited[currentID] = true
		current, ok := snapshots[currentID]
		if !ok {
			return errors.New("snapshot parent not found")
		}
		if current.Status == "archived" {
			return errors.New("snapshot chain contains archived snapshot")
		}
		if (!isTarget || requireTargetPublished) && current.Status != "published" {
			return fmt.Errorf("snapshot %d is not published", current.ID)
		}
		if current.ParentSnapshotID == nil {
			break
		}
		currentID = *current.ParentSnapshotID
		isTarget = false
	}
	return nil
}

func (s *MemoryStore) ListSystemTemplates() []SystemTemplate {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]SystemTemplate, 0, len(s.templates))
	for _, template := range s.templates {
		result = append(result, template)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *MemoryStore) CreateSystemTemplate(input CreateSystemTemplateInput) (SystemTemplate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.allocID()
	template := SystemTemplate{
		ID:                 id,
		Name:               input.Name,
		OSType:             input.OSType,
		ImageVersionID:     input.ImageVersionID,
		RequiredBootMode:   input.RequiredBootMode,
		MinMemory:          input.MinMemory,
		MinDisk:            input.MinDisk,
		RequiresTPM:        input.RequiresTPM,
		RequiresSecureBoot: input.RequiresSecureBoot,
		Description:        input.Description,
		CreatedAt:          time.Now().UTC(),
	}
	s.templates[id] = template
	return template, nil
}

func (s *MemoryStore) GetSystemTemplate(id int64) (SystemTemplate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	template, ok := s.templates[id]
	return template, ok
}

func (s *MemoryStore) Dashboard() Dashboard {
	s.mu.Lock()
	defer s.mu.Unlock()
	dashboard := Dashboard{ImageCount: len(s.images)}
	for _, terminal := range s.terminals {
		if terminal.Status == "online_guest" || terminal.Status == "online_cloudos" {
			dashboard.OnlineTerminals++
		}
	}
	for _, target := range s.taskTargets {
		switch target.Status {
		case "running", "claimed", "pending":
			dashboard.RunningTasks++
		case "failed":
			dashboard.FailedTasks++
		}
	}
	return dashboard
}

func (s *MemoryStore) Settings() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := map[string]string{}
	for key, value := range s.settings {
		result[key] = value
	}
	return result
}

func (s *MemoryStore) UpdateSettings(values map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range values {
		s.settings[key] = value
	}
}

func (s *MemoryStore) allocID() int64 {
	id := s.nextID
	s.nextID++
	return id
}

func randomToken() string {
	bytes := make([]byte, 24)
	if _, err := rand.Read(bytes); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(bytes)
}

func statusForAgent(agentMode string) string {
	if agentMode == "guest" {
		return "online_guest"
	}
	return "online_cloudos"
}

func fallback(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

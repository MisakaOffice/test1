package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"clouddesktop/server/internal/auth"
)

type SQLiteStore struct {
	db *sql.DB
}

func OpenSQLite(path string) (*SQLiteStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &SQLiteStore{db: db}
	if err := store.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if err := store.ensureDefaultAdmin(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS admin_users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at TEXT NOT NULL,
	last_login_at TEXT
);
CREATE TABLE IF NOT EXISTS terminals (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	mac TEXT NOT NULL UNIQUE,
	ip TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	boot_mode TEXT NOT NULL DEFAULT '',
	agent_mode TEXT NOT NULL DEFAULT '',
	cpu TEXT NOT NULL DEFAULT '',
	memory INTEGER NOT NULL DEFAULT 0,
	disk_size INTEGER NOT NULL DEFAULT 0,
	current_template_id INTEGER,
	current_image_version_id INTEGER,
	status TEXT NOT NULL,
	token TEXT NOT NULL UNIQUE,
	last_seen_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS images (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	os_type TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS image_versions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	image_id INTEGER NOT NULL,
	version TEXT NOT NULL,
	format TEXT NOT NULL,
	file_path TEXT NOT NULL DEFAULT '',
	virtual_size INTEGER NOT NULL DEFAULT 0,
	actual_size INTEGER NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL DEFAULT '',
	boot_modes TEXT NOT NULL DEFAULT '',
	partition_table TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	created_from_terminal_id INTEGER,
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	image_id INTEGER NOT NULL,
	parent_snapshot_id INTEGER,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	file_path TEXT NOT NULL,
	backing_file TEXT NOT NULL DEFAULT '',
	virtual_size INTEGER NOT NULL,
	actual_size INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	boot_mode TEXT NOT NULL,
	partition_table TEXT NOT NULL,
	status TEXT NOT NULL,
	created_from_terminal_id INTEGER,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_snapshots_image_id ON snapshots(image_id);
CREATE INDEX IF NOT EXISTS idx_snapshots_parent_snapshot_id ON snapshots(parent_snapshot_id);
CREATE INDEX IF NOT EXISTS idx_snapshots_status ON snapshots(status);
CREATE TABLE IF NOT EXISTS system_templates (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	os_type TEXT NOT NULL,
	image_version_id INTEGER NOT NULL,
	required_boot_mode TEXT NOT NULL DEFAULT '',
	min_memory INTEGER NOT NULL DEFAULT 0,
	min_disk INTEGER NOT NULL DEFAULT 0,
	requires_tpm INTEGER NOT NULL DEFAULT 0,
	requires_secure_boot INTEGER NOT NULL DEFAULT 0,
	description TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tasks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	type TEXT NOT NULL,
	status TEXT NOT NULL,
	target_scope TEXT NOT NULL,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_by TEXT NOT NULL DEFAULT 'admin',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS task_targets (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id INTEGER NOT NULL,
	terminal_id INTEGER NOT NULL,
	type TEXT NOT NULL,
	status TEXT NOT NULL,
	progress INTEGER NOT NULL DEFAULT 0,
	stage TEXT NOT NULL DEFAULT '',
	error_code TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`)
	if err != nil {
		return err
	}

	defaults := map[string]string{
		"listen_addr":          ":8080",
		"image_repository":     "data/images",
		"pxe_root":             "data/pxe",
		"download_concurrency": "8",
	}
	for key, value := range defaults {
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO settings(key, value) VALUES(?, ?)`, key, value); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) ensureDefaultAdmin() error {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM admin_users`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	hash, err := auth.HashPassword("admin123")
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO admin_users(username, password_hash, created_at) VALUES(?, ?, ?)`,
		"admin",
		hash,
		nowText(),
	)
	return err
}

func (s *SQLiteStore) FindAdminByUsername(username string) (AdminUser, bool) {
	row := s.db.QueryRow(`SELECT id, username, password_hash, created_at, last_login_at FROM admin_users WHERE username = ?`, username)
	admin, err := scanAdmin(row)
	return admin, err == nil
}

func (s *SQLiteStore) ListTerminals() []Terminal {
	rows, err := s.db.Query(`SELECT id, name, mac, ip, hostname, boot_mode, agent_mode, cpu, memory, disk_size, current_template_id, current_image_version_id, status, token, last_seen_at, created_at FROM terminals ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []Terminal
	for rows.Next() {
		terminal, err := scanTerminal(rows)
		if err == nil {
			result = append(result, terminal)
		}
	}
	return result
}

func (s *SQLiteStore) GetTerminal(id int64) (Terminal, bool) {
	row := s.db.QueryRow(`SELECT id, name, mac, ip, hostname, boot_mode, agent_mode, cpu, memory, disk_size, current_template_id, current_image_version_id, status, token, last_seen_at, created_at FROM terminals WHERE id = ?`, id)
	terminal, err := scanTerminal(row)
	return terminal, err == nil
}

func (s *SQLiteStore) RegisterTerminal(input RegisterTerminalInput) (Terminal, error) {
	if strings.TrimSpace(input.MAC) == "" {
		return Terminal{}, errors.New("mac is required")
	}
	status := statusForAgent(input.AgentMode)
	now := nowText()
	row := s.db.QueryRow(`SELECT id, token FROM terminals WHERE lower(mac) = lower(?)`, input.MAC)
	var existingID int64
	var token string
	switch err := row.Scan(&existingID, &token); {
	case err == nil:
		_, err = s.db.Exec(`UPDATE terminals SET name = ?, ip = ?, hostname = ?, boot_mode = ?, agent_mode = ?, cpu = ?, memory = ?, disk_size = ?, status = ?, last_seen_at = ? WHERE id = ?`,
			fallback(input.Name, input.Hostname, input.MAC),
			input.IP,
			input.Hostname,
			input.BootMode,
			input.AgentMode,
			input.CPU,
			input.Memory,
			input.DiskSize,
			status,
			now,
			existingID,
		)
		if err != nil {
			return Terminal{}, err
		}
		terminal, _ := s.GetTerminal(existingID)
		return terminal, nil
	case errors.Is(err, sql.ErrNoRows):
	default:
		return Terminal{}, err
	}

	token = randomToken()
	res, err := s.db.Exec(`INSERT INTO terminals(name, mac, ip, hostname, boot_mode, agent_mode, cpu, memory, disk_size, status, token, last_seen_at, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		fallback(input.Name, input.Hostname, input.MAC),
		input.MAC,
		input.IP,
		input.Hostname,
		input.BootMode,
		input.AgentMode,
		input.CPU,
		input.Memory,
		input.DiskSize,
		status,
		token,
		now,
		now,
	)
	if err != nil {
		return Terminal{}, err
	}
	id, _ := res.LastInsertId()
	terminal, _ := s.GetTerminal(id)
	return terminal, nil
}

func (s *SQLiteStore) FindTerminalByToken(token string) (Terminal, bool) {
	row := s.db.QueryRow(`SELECT id, name, mac, ip, hostname, boot_mode, agent_mode, cpu, memory, disk_size, current_template_id, current_image_version_id, status, token, last_seen_at, created_at FROM terminals WHERE token = ?`, token)
	terminal, err := scanTerminal(row)
	return terminal, err == nil
}

func (s *SQLiteStore) UpdateHeartbeat(token string, input HeartbeatInput) (Terminal, error) {
	terminal, ok := s.FindTerminalByToken(token)
	if !ok {
		return Terminal{}, errors.New("terminal token not found")
	}
	status := fallback(input.Status, terminal.Status)
	ip := fallback(input.IP, terminal.IP)
	if _, err := s.db.Exec(`UPDATE terminals SET status = ?, ip = ?, last_seen_at = ? WHERE token = ?`, status, ip, nowText(), token); err != nil {
		return Terminal{}, err
	}
	updated, _ := s.FindTerminalByToken(token)
	return updated, nil
}

func (s *SQLiteStore) CreateTask(taskType string, terminalIDs []int64, payload map[string]any) (int64, error) {
	if len(terminalIDs) == 0 {
		return 0, errors.New("at least one terminal is required")
	}
	payloadBytes, _ := json.Marshal(payload)
	payloadText := string(payloadBytes)
	now := nowText()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO tasks(type, status, target_scope, payload_json, created_by, created_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		taskType, "pending", "selected", payloadText, "admin", now, now)
	if err != nil {
		return 0, err
	}
	taskID, _ := res.LastInsertId()
	for _, terminalID := range terminalIDs {
		if _, err := tx.Exec(`INSERT INTO task_targets(task_id, terminal_id, type, status, progress, payload_json, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?)`,
			taskID, terminalID, taskType, "pending", 0, payloadText, now); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return taskID, nil
}

func (s *SQLiteStore) ListTasks() []TaskTarget {
	rows, err := s.db.Query(`
SELECT tt.id, tt.task_id, tt.terminal_id, COALESCE(t.name, ''), COALESCE(t.ip, ''), tt.type, tt.status, tt.progress, tt.stage, tt.error_code, tt.error_message, tt.payload_json, tt.updated_at
FROM task_targets tt
LEFT JOIN terminals t ON t.id = tt.terminal_id
ORDER BY tt.id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []TaskTarget
	for rows.Next() {
		target, err := scanTaskTargetWithTerminal(rows)
		if err == nil {
			result = append(result, target)
		}
	}
	return result
}

func (s *SQLiteStore) ListTasksForToken(token string) ([]TaskTarget, error) {
	terminal, ok := s.FindTerminalByToken(token)
	if !ok {
		return nil, errors.New("terminal token not found")
	}
	now := nowText()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, task_id, terminal_id, type, status, progress, stage, error_code, error_message, payload_json, updated_at FROM task_targets WHERE terminal_id = ? AND status IN ('pending', 'retrying') ORDER BY id`, terminal.ID)
	if err != nil {
		return nil, err
	}
	var result []TaskTarget
	for rows.Next() {
		target, err := scanTaskTarget(rows)
		if err == nil {
			target.Status = "claimed"
			target.UpdatedAt = parseTime(now)
			result = append(result, target)
		}
	}
	rows.Close()
	for _, target := range result {
		if _, err := tx.Exec(`UPDATE task_targets SET status = ?, updated_at = ? WHERE id = ?`, "claimed", now, target.ID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *SQLiteStore) UpdateTaskProgress(token string, taskID int64, input TaskProgressInput) error {
	terminal, ok := s.FindTerminalByToken(token)
	if !ok {
		return errors.New("terminal token not found")
	}
	status := input.Status
	if status == "" {
		status = "running"
	}
	res, err := s.db.Exec(`UPDATE task_targets SET status = ?, progress = ?, stage = ?, error_code = ?, error_message = ?, updated_at = ? WHERE task_id = ? AND terminal_id = ?`,
		status,
		input.Progress,
		input.Stage,
		input.ErrorCode,
		fallback(input.ErrorMessage, input.Message),
		nowText(),
		taskID,
		terminal.ID,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return errors.New("task target not found")
	}
	return nil
}

func (s *SQLiteStore) ListImages() []Image {
	rows, err := s.db.Query(`SELECT id, name, os_type, description, created_at FROM images ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []Image
	for rows.Next() {
		var image Image
		var createdAt string
		if err := rows.Scan(&image.ID, &image.Name, &image.OSType, &image.Description, &createdAt); err == nil {
			image.CreatedAt = parseTime(createdAt)
			result = append(result, image)
		}
	}
	return result
}

func (s *SQLiteStore) CreateImage(input CreateImageInput) (Image, error) {
	now := nowText()
	tx, err := s.db.Begin()
	if err != nil {
		return Image{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO images(name, os_type, description, created_at) VALUES(?, ?, ?, ?)`, input.Name, input.OSType, input.Description, now)
	if err != nil {
		return Image{}, err
	}
	imageID, _ := res.LastInsertId()
	if _, err := tx.Exec(`INSERT INTO image_versions(image_id, version, format, file_path, virtual_size, actual_size, sha256, boot_modes, partition_table, status, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		imageID,
		fallback(input.Version, "v1"),
		fallback(input.Format, "qcow2"),
		input.FilePath,
		input.VirtualSize,
		input.ActualSize,
		input.SHA256,
		input.BootModes,
		input.PartitionTable,
		"draft",
		now,
	); err != nil {
		return Image{}, err
	}
	if err := tx.Commit(); err != nil {
		return Image{}, err
	}
	return Image{ID: imageID, Name: input.Name, OSType: input.OSType, Description: input.Description, CreatedAt: parseTime(now)}, nil
}

func (s *SQLiteStore) PublishImage(id int64) (Image, error) {
	image := Image{}
	var createdAt string
	if err := s.db.QueryRow(`SELECT id, name, os_type, description, created_at FROM images WHERE id = ?`, id).
		Scan(&image.ID, &image.Name, &image.OSType, &image.Description, &createdAt); err != nil {
		return Image{}, errors.New("image not found")
	}
	image.CreatedAt = parseTime(createdAt)
	if _, err := s.db.Exec(`UPDATE image_versions SET status = 'published' WHERE image_id = ?`, id); err != nil {
		return Image{}, err
	}
	return image, nil
}

func (s *SQLiteStore) ListImageVersions() []ImageVersion {
	rows, err := s.db.Query(`SELECT id, image_id, version, format, file_path, virtual_size, actual_size, sha256, boot_modes, partition_table, status, created_from_terminal_id, created_at FROM image_versions ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []ImageVersion
	for rows.Next() {
		version, err := scanImageVersion(rows)
		if err == nil {
			result = append(result, version)
		}
	}
	return result
}

func (s *SQLiteStore) GetImageVersion(id int64) (ImageVersion, bool) {
	row := s.db.QueryRow(`SELECT id, image_id, version, format, file_path, virtual_size, actual_size, sha256, boot_modes, partition_table, status, created_from_terminal_id, created_at FROM image_versions WHERE id = ?`, id)
	version, err := scanImageVersion(row)
	return version, err == nil
}

func (s *SQLiteStore) ListSnapshots() []Snapshot {
	rows, err := s.db.Query(`
		SELECT s.id, s.image_id, s.parent_snapshot_id, s.name, s.description, s.file_path, s.backing_file,
		       s.virtual_size, s.actual_size, s.sha256, s.boot_mode, s.partition_table, s.status,
		       s.created_from_terminal_id, s.created_at, COUNT(child.id)
		FROM snapshots s
		LEFT JOIN snapshots child ON child.parent_snapshot_id = s.id
		GROUP BY s.id
		ORDER BY s.id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []Snapshot
	for rows.Next() {
		if snapshot, err := scanSnapshot(rows); err == nil {
			result = append(result, snapshot)
		}
	}
	return result
}

func (s *SQLiteStore) GetSnapshot(id int64) (Snapshot, bool) {
	row := s.db.QueryRow(`
		SELECT s.id, s.image_id, s.parent_snapshot_id, s.name, s.description, s.file_path, s.backing_file,
		       s.virtual_size, s.actual_size, s.sha256, s.boot_mode, s.partition_table, s.status,
		       s.created_from_terminal_id, s.created_at,
		       (SELECT COUNT(*) FROM snapshots child WHERE child.parent_snapshot_id = s.id)
		FROM snapshots s WHERE s.id = ?`, id)
	snapshot, err := scanSnapshot(row)
	return snapshot, err == nil
}

func (s *SQLiteStore) CreateSnapshot(input CreateSnapshotInput) (Snapshot, error) {
	if err := validateSnapshotInput(input); err != nil {
		return Snapshot{}, err
	}
	var imageExists bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM images WHERE id = ?)`, input.ImageID).Scan(&imageExists); err != nil {
		return Snapshot{}, err
	}
	if !imageExists {
		return Snapshot{}, errors.New("image not found")
	}
	if input.CreatedFromTerminalID != nil {
		if _, ok := s.GetTerminal(*input.CreatedFromTerminalID); !ok {
			return Snapshot{}, errors.New("terminal not found")
		}
	}
	if input.ParentSnapshotID != nil {
		parent, ok := s.GetSnapshot(*input.ParentSnapshotID)
		if !ok {
			return Snapshot{}, errors.New("snapshot parent not found")
		}
		if parent.Status == "archived" {
			return Snapshot{}, errors.New("snapshot parent is archived")
		}
		if parent.ImageID == nil || *parent.ImageID != input.ImageID {
			return Snapshot{}, errors.New("snapshot parent belongs to a different image")
		}
		if input.BackingFile != "" && input.BackingFile != parent.FilePath {
			return Snapshot{}, errors.New("snapshot backing file does not match parent")
		}
	}
	now := nowText()
	result, err := s.db.Exec(`
		INSERT INTO snapshots(image_id, parent_snapshot_id, name, description, file_path, backing_file,
			virtual_size, actual_size, sha256, boot_mode, partition_table, status, created_from_terminal_id, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		input.ImageID, input.ParentSnapshotID, input.Name, input.Description, input.FilePath, input.BackingFile,
		input.VirtualSize, input.ActualSize, input.SHA256, "UEFI", "GPT", "draft", input.CreatedFromTerminalID, now)
	if err != nil {
		return Snapshot{}, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return Snapshot{}, err
	}
	snapshot, ok := s.GetSnapshot(id)
	if !ok {
		return Snapshot{}, errors.New("failed to load created snapshot")
	}
	return snapshot, nil
}

func (s *SQLiteStore) PublishSnapshot(id int64) (Snapshot, error) {
	snapshot, ok := s.GetSnapshot(id)
	if !ok {
		return Snapshot{}, errors.New("snapshot not found")
	}
	if snapshot.Status == "archived" {
		return Snapshot{}, errors.New("snapshot is archived")
	}
	if err := s.validateSQLiteSnapshotChain(id, false); err != nil {
		return Snapshot{}, err
	}
	if _, err := s.db.Exec(`UPDATE snapshots SET status = 'published' WHERE id = ?`, id); err != nil {
		return Snapshot{}, err
	}
	result, ok := s.GetSnapshot(id)
	if !ok {
		return Snapshot{}, errors.New("failed to load published snapshot")
	}
	return result, nil
}

func (s *SQLiteStore) ArchiveSnapshot(id int64) (Snapshot, error) {
	snapshot, ok := s.GetSnapshot(id)
	if !ok {
		return Snapshot{}, errors.New("snapshot not found")
	}
	if snapshot.ChildrenCount > 0 {
		return Snapshot{}, errors.New("snapshot has children")
	}
	if snapshot.Status == "archived" {
		return Snapshot{}, errors.New("snapshot is already archived")
	}
	if _, err := s.db.Exec(`UPDATE snapshots SET status = 'archived' WHERE id = ?`, id); err != nil {
		return Snapshot{}, err
	}
	result, ok := s.GetSnapshot(id)
	if !ok {
		return Snapshot{}, errors.New("failed to load archived snapshot")
	}
	return result, nil
}

func (s *SQLiteStore) RestoreSnapshot(id int64, terminalIDs []int64, targetDisk string, destructiveAcknowledged bool) (int64, error) {
	if len(terminalIDs) == 0 {
		return 0, errors.New("at least one terminal is required")
	}
	if strings.TrimSpace(targetDisk) == "" {
		return 0, errors.New("target disk is required")
	}
	if !destructiveAcknowledged {
		return 0, errors.New("destructive acknowledgement is required")
	}
	if err := s.validateSQLiteSnapshotChain(id, true); err != nil {
		return 0, err
	}
	for _, terminalID := range terminalIDs {
		if _, ok := s.GetTerminal(terminalID); !ok {
			return 0, errors.New("terminal not found")
		}
	}
	return s.CreateTask("restore_snapshot", terminalIDs, map[string]any{
		"snapshot_id":              id,
		"terminal_ids":             terminalIDs,
		"target_disk":              targetDisk,
		"materialization_mode":     "disk",
		"destructive_acknowledged": true,
	})
}

func (s *SQLiteStore) validateSQLiteSnapshotChain(startID int64, requireTargetPublished bool) error {
	visited := map[int64]bool{}
	currentID := startID
	isTarget := true
	for currentID != 0 {
		if visited[currentID] {
			return errors.New("snapshot chain is invalid: cycle detected")
		}
		visited[currentID] = true
		current, ok := s.GetSnapshot(currentID)
		if !ok {
			return errors.New("snapshot parent not found")
		}
		if current.Status == "archived" {
			return errors.New("snapshot chain contains archived snapshot")
		}
		if (!isTarget || requireTargetPublished) && current.Status != "published" {
			return errors.New("snapshot chain contains unpublished snapshot")
		}
		if current.ParentSnapshotID == nil {
			break
		}
		currentID = *current.ParentSnapshotID
		isTarget = false
	}
	return nil
}

func (s *SQLiteStore) ListSystemTemplates() []SystemTemplate {
	rows, err := s.db.Query(`SELECT id, name, os_type, image_version_id, required_boot_mode, min_memory, min_disk, requires_tpm, requires_secure_boot, description, created_at FROM system_templates ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []SystemTemplate
	for rows.Next() {
		template, err := scanSystemTemplate(rows)
		if err == nil {
			result = append(result, template)
		}
	}
	return result
}

func (s *SQLiteStore) CreateSystemTemplate(input CreateSystemTemplateInput) (SystemTemplate, error) {
	now := nowText()
	res, err := s.db.Exec(`INSERT INTO system_templates(name, os_type, image_version_id, required_boot_mode, min_memory, min_disk, requires_tpm, requires_secure_boot, description, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		input.Name,
		input.OSType,
		input.ImageVersionID,
		input.RequiredBootMode,
		input.MinMemory,
		input.MinDisk,
		boolInt(input.RequiresTPM),
		boolInt(input.RequiresSecureBoot),
		input.Description,
		now,
	)
	if err != nil {
		return SystemTemplate{}, err
	}
	id, _ := res.LastInsertId()
	template, _ := s.GetSystemTemplate(id)
	return template, nil
}

func (s *SQLiteStore) GetSystemTemplate(id int64) (SystemTemplate, bool) {
	row := s.db.QueryRow(`SELECT id, name, os_type, image_version_id, required_boot_mode, min_memory, min_disk, requires_tpm, requires_secure_boot, description, created_at FROM system_templates WHERE id = ?`, id)
	template, err := scanSystemTemplate(row)
	return template, err == nil
}

func (s *SQLiteStore) Dashboard() Dashboard {
	var dashboard Dashboard
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM terminals WHERE status IN ('online_guest', 'online_cloudos')`).Scan(&dashboard.OnlineTerminals)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM task_targets WHERE status IN ('pending', 'claimed', 'running')`).Scan(&dashboard.RunningTasks)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM task_targets WHERE status = 'failed'`).Scan(&dashboard.FailedTasks)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM images`).Scan(&dashboard.ImageCount)
	return dashboard
}

func (s *SQLiteStore) Settings() map[string]string {
	rows, err := s.db.Query(`SELECT key, value FROM settings ORDER BY key`)
	if err != nil {
		return map[string]string{}
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err == nil {
			result[key] = value
		}
	}
	return result
}

func (s *SQLiteStore) UpdateSettings(values map[string]string) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		_, _ = s.db.Exec(`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, values[key])
	}
}

type scanner interface {
	Scan(dest ...any) error
}

func scanAdmin(row scanner) (AdminUser, error) {
	var admin AdminUser
	var createdAt string
	var lastLogin sql.NullString
	if err := row.Scan(&admin.ID, &admin.Username, &admin.PasswordHash, &createdAt, &lastLogin); err != nil {
		return AdminUser{}, err
	}
	admin.CreatedAt = parseTime(createdAt)
	if lastLogin.Valid {
		t := parseTime(lastLogin.String)
		admin.LastLoginAt = &t
	}
	return admin, nil
}

func scanTerminal(row scanner) (Terminal, error) {
	var terminal Terminal
	var currentTemplateID, currentImageVersionID sql.NullInt64
	var lastSeenAt, createdAt string
	if err := row.Scan(
		&terminal.ID,
		&terminal.Name,
		&terminal.MAC,
		&terminal.IP,
		&terminal.Hostname,
		&terminal.BootMode,
		&terminal.AgentMode,
		&terminal.CPU,
		&terminal.Memory,
		&terminal.DiskSize,
		&currentTemplateID,
		&currentImageVersionID,
		&terminal.Status,
		&terminal.Token,
		&lastSeenAt,
		&createdAt,
	); err != nil {
		return Terminal{}, err
	}
	if currentTemplateID.Valid {
		terminal.CurrentTemplateID = &currentTemplateID.Int64
	}
	if currentImageVersionID.Valid {
		terminal.CurrentImageVersionID = &currentImageVersionID.Int64
	}
	terminal.LastSeenAt = parseTime(lastSeenAt)
	terminal.CreatedAt = parseTime(createdAt)
	return terminal, nil
}

func scanTaskTarget(row scanner) (TaskTarget, error) {
	var target TaskTarget
	var updatedAt string
	if err := row.Scan(
		&target.ID,
		&target.TaskID,
		&target.TerminalID,
		&target.Type,
		&target.Status,
		&target.Progress,
		&target.Stage,
		&target.ErrorCode,
		&target.ErrorMessage,
		&target.PayloadJSON,
		&updatedAt,
	); err != nil {
		return TaskTarget{}, err
	}
	target.UpdatedAt = parseTime(updatedAt)
	return target, nil
}

func scanTaskTargetWithTerminal(row scanner) (TaskTarget, error) {
	var target TaskTarget
	var updatedAt string
	if err := row.Scan(
		&target.ID,
		&target.TaskID,
		&target.TerminalID,
		&target.TerminalName,
		&target.TerminalIP,
		&target.Type,
		&target.Status,
		&target.Progress,
		&target.Stage,
		&target.ErrorCode,
		&target.ErrorMessage,
		&target.PayloadJSON,
		&updatedAt,
	); err != nil {
		return TaskTarget{}, err
	}
	target.UpdatedAt = parseTime(updatedAt)
	return target, nil
}

func scanImageVersion(row scanner) (ImageVersion, error) {
	var version ImageVersion
	var createdFrom sql.NullInt64
	var createdAt string
	if err := row.Scan(
		&version.ID,
		&version.ImageID,
		&version.Version,
		&version.Format,
		&version.FilePath,
		&version.VirtualSize,
		&version.ActualSize,
		&version.SHA256,
		&version.BootModes,
		&version.PartitionTable,
		&version.Status,
		&createdFrom,
		&createdAt,
	); err != nil {
		return ImageVersion{}, err
	}
	if createdFrom.Valid {
		version.CreatedFromTerminalID = &createdFrom.Int64
	}
	version.CreatedAt = parseTime(createdAt)
	return version, nil
}

func scanSystemTemplate(row scanner) (SystemTemplate, error) {
	var template SystemTemplate
	var requiresTPM, requiresSecureBoot int
	var createdAt string
	if err := row.Scan(
		&template.ID,
		&template.Name,
		&template.OSType,
		&template.ImageVersionID,
		&template.RequiredBootMode,
		&template.MinMemory,
		&template.MinDisk,
		&requiresTPM,
		&requiresSecureBoot,
		&template.Description,
		&createdAt,
	); err != nil {
		return SystemTemplate{}, err
	}
	template.RequiresTPM = requiresTPM == 1
	template.RequiresSecureBoot = requiresSecureBoot == 1
	template.CreatedAt = parseTime(createdAt)
	return template, nil
}

func scanSnapshot(row scanner) (Snapshot, error) {
	var snapshot Snapshot
	var imageID, parentID, terminalID sql.NullInt64
	var createdAt string
	if err := row.Scan(
		&snapshot.ID,
		&imageID,
		&parentID,
		&snapshot.Name,
		&snapshot.Description,
		&snapshot.FilePath,
		&snapshot.BackingFile,
		&snapshot.VirtualSize,
		&snapshot.ActualSize,
		&snapshot.SHA256,
		&snapshot.BootMode,
		&snapshot.PartitionTable,
		&snapshot.Status,
		&terminalID,
		&createdAt,
		&snapshot.ChildrenCount,
	); err != nil {
		return Snapshot{}, err
	}
	if imageID.Valid {
		snapshot.ImageID = &imageID.Int64
	}
	if parentID.Valid {
		snapshot.ParentSnapshotID = &parentID.Int64
	}
	if terminalID.Valid {
		snapshot.CreatedFromTerminalID = &terminalID.Int64
	}
	snapshot.CreatedAt = parseTime(createdAt)
	return snapshot, nil
}

func nowText() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return t
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

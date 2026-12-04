package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"clouddesktop/server/internal/store"
)

func TestHealthEndpointReportsOK(t *testing.T) {
	router := NewRouter(store.NewMemoryStore())

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}

	var body map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("unexpected status: %v", body)
	}
}

func TestCORSAllowsElectronRendererOrigin(t *testing.T) {
	router := NewRouter(store.NewMemoryStore())

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}
	if got := res.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("unexpected Access-Control-Allow-Origin: %q", got)
	}
	if got := res.Header().Get("Access-Control-Allow-Headers"); got == "" {
		t.Fatal("expected Access-Control-Allow-Headers")
	}
}

func TestCORSHandlesPreflight(t *testing.T) {
	router := NewRouter(store.NewMemoryStore())

	req := httptest.NewRequest(http.MethodOptions, "/api/health", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", res.Code)
	}
	if got := res.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("unexpected Access-Control-Allow-Origin: %q", got)
	}
}

func TestLoginWithDefaultAdminReturnsToken(t *testing.T) {
	router := NewRouter(store.NewMemoryStore())
	payload := []byte(`{"username":"admin","password":"admin123"}`)

	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", res.Code, res.Body.String())
	}

	var body map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["token"] == "" {
		t.Fatal("expected token")
	}
}

func TestAgentRegisterThenHeartbeatAndClaimTask(t *testing.T) {
	st := store.NewMemoryStore()
	router := NewRouter(st)

	registerBody := []byte(`{"name":"pc-01","mac":"00:11:22:33:44:55","ip":"192.168.1.21","hostname":"pc-01","boot_mode":"UEFI","agent_mode":"cloudos","cpu":"Intel i5","memory":8589934592,"disk_size":274877906944}`)
	registerReq := httptest.NewRequest(http.MethodPost, "/api/agent/register", bytes.NewReader(registerBody))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRes := httptest.NewRecorder()
	router.ServeHTTP(registerRes, registerReq)

	if registerRes.Code != http.StatusOK {
		t.Fatalf("expected register 200, got %d: %s", registerRes.Code, registerRes.Body.String())
	}

	var registered struct {
		TerminalID int64  `json:"terminal_id"`
		Token      string `json:"terminal_token"`
	}
	if err := json.Unmarshal(registerRes.Body.Bytes(), &registered); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	if registered.TerminalID == 0 || registered.Token == "" {
		t.Fatalf("unexpected register response: %+v", registered)
	}

	taskID, err := st.CreateTask("reboot", []int64{registered.TerminalID}, map[string]any{"reason": "test"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	heartbeatBody := []byte(`{"status":"online_cloudos","ip":"192.168.1.21","current_system":"cloudos"}`)
	heartbeatReq := httptest.NewRequest(http.MethodPost, "/api/agent/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatReq.Header.Set("Authorization", "Bearer "+registered.Token)
	heartbeatRes := httptest.NewRecorder()
	router.ServeHTTP(heartbeatRes, heartbeatReq)

	if heartbeatRes.Code != http.StatusOK {
		t.Fatalf("expected heartbeat 200, got %d: %s", heartbeatRes.Code, heartbeatRes.Body.String())
	}

	tasksReq := httptest.NewRequest(http.MethodGet, "/api/agent/tasks", nil)
	tasksReq.Header.Set("Authorization", "Bearer "+registered.Token)
	tasksRes := httptest.NewRecorder()
	router.ServeHTTP(tasksRes, tasksReq)

	if tasksRes.Code != http.StatusOK {
		t.Fatalf("expected tasks 200, got %d: %s", tasksRes.Code, tasksRes.Body.String())
	}

	var tasksBody []struct {
		ID     int64  `json:"id"`
		Type   string `json:"type"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(tasksRes.Body.Bytes(), &tasksBody); err != nil {
		t.Fatalf("decode tasks: %v", err)
	}
	if len(tasksBody) != 1 || tasksBody[0].ID != taskID || tasksBody[0].Type != "reboot" || tasksBody[0].Status != "claimed" {
		t.Fatalf("unexpected tasks: %+v", tasksBody)
	}
}

func TestCreateBatchTerminalCommandCreatesOneTaskForMultipleTargets(t *testing.T) {
	st := store.NewMemoryStore()
	router := NewRouter(st)

	first := registerTestTerminal(t, st, "pc-01", "00:11:22:33:44:01", "192.168.1.21")
	second := registerTestTerminal(t, st, "pc-02", "00:11:22:33:44:02", "192.168.1.22")
	payload := []byte(`{"terminal_ids":[` + strconv.FormatInt(first.ID, 10) + `,` + strconv.FormatInt(second.ID, 10) + `],"type":"reboot","payload":{"reason":"demo"}}`)

	req := httptest.NewRequest(http.MethodPost, "/api/terminals/commands", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", res.Code, res.Body.String())
	}
	var body struct {
		TaskID      int64 `json:"task_id"`
		TargetCount int   `json:"target_count"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.TaskID == 0 || body.TargetCount != 2 {
		t.Fatalf("unexpected response: %+v", body)
	}

	targets := st.ListTasks()
	if len(targets) != 2 {
		t.Fatalf("expected 2 targets, got %+v", targets)
	}
	for _, target := range targets {
		if target.TaskID != body.TaskID || target.Type != "reboot" || target.Status != "pending" {
			t.Fatalf("unexpected target: %+v", target)
		}
	}
}

func TestListTasksIncludesTerminalNameAndIP(t *testing.T) {
	st := store.NewMemoryStore()
	router := NewRouter(st)

	terminal := registerTestTerminal(t, st, "teacher-pc", "00:11:22:33:44:77", "192.168.1.77")
	taskID, err := st.CreateTask("restore_system", []int64{terminal.ID}, map[string]any{})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", res.Code, res.Body.String())
	}
	var body []struct {
		TaskID       int64  `json:"task_id"`
		TerminalID   int64  `json:"terminal_id"`
		TerminalName string `json:"terminal_name"`
		TerminalIP   string `json:"terminal_ip"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body) != 1 {
		t.Fatalf("expected one task target, got %+v", body)
	}
	if body[0].TaskID != taskID || body[0].TerminalName != "teacher-pc" || body[0].TerminalIP != "192.168.1.77" {
		t.Fatalf("unexpected task response: %+v", body[0])
	}
}

func TestAgentImageDownloadSupportsHTTPRange(t *testing.T) {
	st := store.NewMemoryStore()
	router := NewRouter(st)
	imagePath := filepath.Join(t.TempDir(), "win10.qcow2")
	if err := os.WriteFile(imagePath, []byte("qcow2-image-content"), 0644); err != nil {
		t.Fatalf("write image: %v", err)
	}
	if _, err := st.CreateImage(store.CreateImageInput{
		Name:           "Windows 10",
		OSType:         "windows10",
		Version:        "v1",
		Format:         "qcow2",
		FilePath:       imagePath,
		SHA256:         "sha",
		BootModes:      "UEFI",
		PartitionTable: "GPT",
	}); err != nil {
		t.Fatalf("create image: %v", err)
	}
	versions := st.ListImageVersions()
	if len(versions) != 1 {
		t.Fatalf("expected one version, got %+v", versions)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/agent/images/"+strconv.FormatInt(versions[0].ID, 10)+"/download", nil)
	req.Header.Set("Range", "bytes=0-4")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d: %s", res.Code, res.Body.String())
	}
	if res.Body.String() != "qcow2" {
		t.Fatalf("unexpected body: %q", res.Body.String())
	}
	if res.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("expected Accept-Ranges header, got %q", res.Header().Get("Accept-Ranges"))
	}
}

func TestSnapshotAPIProvidesCRUDPublishRestoreAndArchive(t *testing.T) {
	st := store.NewMemoryStore()
	router := NewRouter(st)
	image, err := st.CreateImage(store.CreateImageInput{
		Name:           "Windows 11",
		OSType:         "windows11",
		Version:        "v1",
		Format:         "qcow2",
		FilePath:       "/tci/snapshots/base.qcow2",
		VirtualSize:    100,
		ActualSize:     50,
		SHA256:         strings.Repeat("a", 64),
		BootModes:      "UEFI",
		PartitionTable: "GPT",
	})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	terminal := registerTestTerminal(t, st, "pc-01", "00:11:22:33:44:88", "192.168.1.88")

	createBody := []byte(`{"image_id":` + strconv.FormatInt(image.ID, 10) + `,"name":"base","file_path":"/tci/snapshots/base.qcow2","virtual_size":100,"actual_size":50,"sha256":"` + strings.Repeat("a", 64) + `","boot_mode":"UEFI","partition_table":"GPT"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/api/snapshots", bytes.NewReader(createBody))
	createReq.Header.Set("Content-Type", "application/json")
	createRes := httptest.NewRecorder()
	router.ServeHTTP(createRes, createReq)
	if createRes.Code != http.StatusOK {
		t.Fatalf("expected snapshot create 200, got %d: %s", createRes.Code, createRes.Body.String())
	}
	var snapshot store.Snapshot
	if err := json.Unmarshal(createRes.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}

	for _, path := range []string{
		"/api/snapshots",
		"/api/snapshots/" + strconv.FormatInt(snapshot.ID, 10),
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d: %s", path, res.Code, res.Body.String())
		}
	}

	action := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	basePath := "/api/snapshots/" + strconv.FormatInt(snapshot.ID, 10)
	if res := action(basePath + "/publish"); res.Code != http.StatusOK {
		t.Fatalf("publish snapshot: expected 200, got %d: %s", res.Code, res.Body.String())
	}

	restoreBody := []byte(`{"terminal_ids":[` + strconv.FormatInt(terminal.ID, 10) + `],"target_disk":"/dev/sdb","destructive_acknowledged":true}`)
	restoreReq := httptest.NewRequest(http.MethodPost, basePath+"/restore", bytes.NewReader(restoreBody))
	restoreReq.Header.Set("Content-Type", "application/json")
	restoreRes := httptest.NewRecorder()
	router.ServeHTTP(restoreRes, restoreReq)
	if restoreRes.Code != http.StatusOK {
		t.Fatalf("restore snapshot: expected 200, got %d: %s", restoreRes.Code, restoreRes.Body.String())
	}
	var restoreResponse struct {
		TaskID int64 `json:"task_id"`
	}
	if err := json.Unmarshal(restoreRes.Body.Bytes(), &restoreResponse); err != nil {
		t.Fatalf("decode restore response: %v", err)
	}
	if restoreResponse.TaskID == 0 {
		t.Fatal("expected restore task id")
	}
	tasks := st.ListTasks()
	if len(tasks) != 1 || tasks[0].TaskID != restoreResponse.TaskID {
		t.Fatalf("unexpected restore tasks: %+v", tasks)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(tasks[0].PayloadJSON), &payload); err != nil {
		t.Fatalf("decode restore payload: %v", err)
	}
	if payload["materialization_mode"] != "disk" || payload["destructive_acknowledged"] != true || payload["snapshot_id"] != float64(snapshot.ID) {
		t.Fatalf("unexpected restore payload: %+v", payload)
	}

	if res := action(basePath + "/archive"); res.Code != http.StatusOK {
		t.Fatalf("archive snapshot: expected 200, got %d: %s", res.Code, res.Body.String())
	}
}

func TestSnapshotAPIRestoreRequiresExplicitDestructiveConfirmation(t *testing.T) {
	st := store.NewMemoryStore()
	router := NewRouter(st)
	image, err := st.CreateImage(store.CreateImageInput{
		Name: "Windows 11", OSType: "windows11", Version: "v1", Format: "qcow2",
		FilePath: "/tci/snapshots/base.qcow2", VirtualSize: 100, ActualSize: 50,
		SHA256: strings.Repeat("a", 64), BootModes: "UEFI", PartitionTable: "GPT",
	})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	snapshot, err := st.CreateSnapshot(store.CreateSnapshotInput{
		ImageID: image.ID, Name: "base", FilePath: "/tci/snapshots/base.qcow2", VirtualSize: 100,
		ActualSize: 50, SHA256: strings.Repeat("a", 64), BootMode: "UEFI", PartitionTable: "GPT",
	})
	if err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	if _, err := st.PublishSnapshot(snapshot.ID); err != nil {
		t.Fatalf("publish snapshot: %v", err)
	}
	terminal := registerTestTerminal(t, st, "pc-01", "00:11:22:33:44:99", "192.168.1.99")
	req := httptest.NewRequest(http.MethodPost, "/api/snapshots/"+strconv.FormatInt(snapshot.ID, 10)+"/restore", bytes.NewReader([]byte(`{"terminal_ids":[`+strconv.FormatInt(terminal.ID, 10)+`],"target_disk":"/dev/sdb"}`)))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without confirmation, got %d: %s", res.Code, res.Body.String())
	}
}

func registerTestTerminal(t *testing.T, st store.Store, name string, mac string, ip string) store.Terminal {
	t.Helper()
	terminal, err := st.RegisterTerminal(store.RegisterTerminalInput{
		Name:      name,
		MAC:       mac,
		IP:        ip,
		Hostname:  name,
		BootMode:  "UEFI",
		AgentMode: "guest",
		CPU:       "Simulated CPU",
		Memory:    8 * 1024 * 1024 * 1024,
		DiskSize:  256 * 1024 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("register terminal: %v", err)
	}
	return terminal
}

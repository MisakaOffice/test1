package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientNormalizesServerURLAndRegistersTerminal(t *testing.T) {
	var sawPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"terminal_id":7,"terminal_token":"token-7"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL + "/")
	result, err := client.Register(RegisterRequest{
		Name:      "pc-01",
		MAC:       "00:11:22:33:44:55",
		IP:        "192.168.1.21",
		Hostname:  "pc-01",
		BootMode:  "UEFI",
		AgentMode: "guest",
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if sawPath != "/api/agent/register" {
		t.Fatalf("unexpected path: %s", sawPath)
	}
	if result.TerminalID != 7 || result.Token != "token-7" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestClientReportsCloudOSEntryRequestAndExplicitFailure(t *testing.T) {
	var requests []TaskProgressRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input TaskProgressRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatalf("decode progress: %v", err)
		}
		requests = append(requests, input)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	task := Task{ID: 19, Type: "restore_snapshot", PayloadJSON: `{"snapshot_id":"snap-001","target_disk":{"path":"/dev/sdb"}}`}
	request, err := client.RequestCloudOSEntry(task)
	if err != nil {
		t.Fatalf("request CloudOS entry: %v", err)
	}
	if request.TaskID != task.ID || request.TaskType != task.Type || request.RebootRequired != true {
		t.Fatalf("unexpected CloudOS request: %+v", request)
	}
	if request.DiskTask.TargetDisk.Path != "/dev/sdb" {
		t.Fatalf("missing target disk: %+v", request)
	}
	if err := client.ReportCloudOSEntryRequest(task); err != nil {
		t.Fatalf("report CloudOS entry request: %v", err)
	}
	if err := client.ReportProgress(task.ID, FailureProgress(task.Type, "TARGET_DISK_NOT_CONFIRMED", "target disk confirmation does not match /dev/sdb")); err != nil {
		t.Fatalf("report failure: %v", err)
	}
	if len(requests) != 2 || requests[0].Stage != "requesting_cloudos" || requests[0].Status != "running" {
		t.Fatalf("unexpected CloudOS request progress: %+v", requests)
	}
	if requests[1].ErrorCode != "TARGET_DISK_NOT_CONFIRMED" || requests[1].Status != "failed" {
		t.Fatalf("unexpected reported progress: %+v", requests)
	}
}

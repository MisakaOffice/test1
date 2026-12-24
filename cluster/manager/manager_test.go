package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"clouddesktop/shared/fleet"
)

func call(t *testing.T, server *Client, token, method, path, body string, want int, result any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+"/api/agent/"+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("%s got %s want %d", path, resp.Status, want)
	}
	if result != nil && want < 300 {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFleetLifecycle(t *testing.T) {
	dir := t.TempDir()
	config, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	config.Listen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client, err := Start(ctx, dir, config)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := New(client.URL, config.ViewerToken)
	if err != nil {
		t.Fatal(err)
	}
	call(t, client, "", "POST", "register", `{}`, 401, nil)
	var tokens []string
	for index := 1; index <= 2; index++ {
		body := fmt.Sprintf(`{"name":"desk","mac":"02:00:00:00:00:0%d","agent_mode":"guest","enrollment_token":"%s"}`, index, config.EnrollmentToken)
		var out struct {
			Token string `json:"terminal_token"`
		}
		call(t, client, "", "POST", "register", body, 200, &out)
		if out.Token == "" {
			t.Fatal("missing token")
		}
		call(t, client, "", "POST", "register", body, 409, nil)
		call(t, client, out.Token, "POST", "heartbeat", `{"current_system":"windows","status":"online_guest","metrics":{"cpu_percent":42}}`, 200, nil)
		tokens = append(tokens, out.Token)
	}
	call(t, client, config.AdminToken, "GET", "tasks", "", 401, nil)
	edit := fleet.Edit{ID: 1, Name: "one", Group: "room"}
	if viewer.Edit(ctx, edit) == nil {
		t.Fatal("viewer wrote")
	}
	if err = client.Edit(ctx, edit); err != nil {
		t.Fatal(err)
	}
	cmd := fleet.Command{IDs: []int64{1, 404}, Type: "notify", Payload: fleet.Payload{Message: "hi"}}
	if client.Dispatch(ctx, cmd) == nil {
		t.Fatal("unknown device accepted")
	}
	cmd.IDs = []int64{1, 2}
	if err = client.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		ID      int64  `json:"id"`
		Payload string `json:"payload_json"`
	}
	call(t, client, tokens[0], "GET", "tasks", "", 200, &tasks)
	if len(tasks) != 1 || tasks[0].Payload != `{"message":"hi"}` {
		t.Fatal(tasks)
	}
	path := fmt.Sprintf("tasks/%d/progress", tasks[0].ID)
	call(t, client, tokens[1], "POST", path, `{"status":"success"}`, 404, nil)
	for range 2 {
		call(t, client, tokens[0], "POST", path, `{"status":"success","progress":100}`, 200, nil)
	}
	call(t, client, tokens[0], "POST", path, `{"status":"running"}`, 409, nil)
	snapshot, err := viewer.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Terminals) != 2 || snapshot.Terminals[0].Group != "room" || !snapshot.Terminals[0].Online || snapshot.Terminals[0].Metrics.CPUPercent != 42 || snapshot.Terminals[0].Inventory.PublicConnection != "局域网" || len(snapshot.Tasks) != 2 || len(snapshot.Audit) < 5 {
		t.Fatalf("snapshot %+v", snapshot)
	}
	if err = client.Edit(ctx, fleet.Edit{ID: 2, Remove: true}); err != nil {
		t.Fatal(err)
	}
	call(t, client, tokens[1], "GET", "tasks", "", 401, nil)
}

func TestStreamingAndBackup(t *testing.T) {
	dir := t.TempDir()
	config, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	config.Listen = "127.0.0.1:0"
	client, err := Start(t.Context(), dir, config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := false
	err = client.Watch(ctx, func(snapshot fleet.Snapshot) { seen = true; cancel() })
	if !seen {
		t.Fatal(err)
	}
	if err := Backup(dir, t.TempDir()+"/export.db"); err != nil {
		t.Fatal(err)
	}
}

func TestTransportBoundary(t *testing.T) {
	for _, url := range []string{"http://10.1.0.1", "http://localhost.example.org", "https://user@site", "https://site?token=1"} {
		if _, err := New(url, "token"); err == nil {
			t.Error(url)
		}
	}
	config, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config.Listen = "0.0.0.0:0"
	if _, err = Start(t.Context(), t.TempDir(), config); err == nil {
		t.Error("plaintext exposed")
	}
}

func TestWakeFrame(t *testing.T) {
	packet, err := wakeFrame("02:11:22:33:44:55")
	if err != nil || len(packet) != 102 || !bytes.Equal(packet[:6], bytes.Repeat([]byte{255}, 6)) || !bytes.Equal(packet[6:], bytes.Repeat([]byte{2, 17, 34, 51, 68, 85}, 16)) {
		t.Fatal(packet, err)
	}
	if _, err = wakeFrame("bad"); err == nil {
		t.Fatal("invalid address")
	}
}

func TestPublicConnectionLabel(t *testing.T) {
	if got := (&server{}).publicConnection(false); got != "" {
		t.Fatal(got)
	}
	if got := (&server{}).publicConnection(true); got != "局域网" {
		t.Fatal(got)
	}
	if got := (&server{config: Config{PublicURL: "https://cluster.example.org:9843"}}).publicConnection(true); got != "已连接" {
		t.Fatal(got)
	}
}

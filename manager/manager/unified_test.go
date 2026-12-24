package manager

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"clouddesktop/shared/fleet"
)

const labMAC = "02:11:22:33:44:50"

func enroll(t *testing.T, client *Client, code, os, id string, want int) string {
	t.Helper()
	role := "guest"
	if os == "cloudos" {
		role = "cloudos"
	}
	var out struct {
		Token string `json:"terminal_token"`
	}
	call(t, client, "", "POST", "register", marshal(map[string]string{"agent_mode": role, "name": "lab", "mac": labMAC, "instance_id": id, "current_system": os, "enrollment_token": code}), want, &out)
	return out.Token
}

func heartbeat(t *testing.T, client *Client, token, os, instance, boot, handoff string, want int) string {
	t.Helper()
	data := map[string]any{"status": "online_guest", "current_system": os, "instance_id": instance, "boot_id": boot, "capabilities": []string{"enter_cloudos", "reboot"}, "handoff": handoff}
	if os == "cloudos" {
		data["status"] = "online_cloudos"
		data["capabilities"] = []string{"boot_system", "shutdown"}
		data["systems"] = []fleet.System{{ID: "win", OS: "windows", Name: "Windows", Alias: "office", Mode: "restore", Revision: "V1.2"}, {ID: "lin", OS: "linux", Name: "Debian", Alias: "class", Mode: "restore", Revision: "V1.7"}}
	}
	var response struct {
		Handoff string `json:"handoff"`
	}
	call(t, client, token, "POST", "heartbeat", marshal(data), want, &response)
	return response.Handoff
}

func TestUnifiedHandoff(t *testing.T) {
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
	cloud := enroll(t, client, config.EnrollmentToken, "cloudos", "cloudos", 200)
	heartbeat(t, client, cloud, "cloudos", "cloudos", "cloud-first", "", 200)
	viewer, _ := New(client.URL, config.ViewerToken)
	bind := func(os, id string) string {
		req := fleet.PairRequest{ID: 1, OS: os, InstanceID: id}
		if _, err := viewer.Pair(ctx, req); err == nil {
			t.Fatal("viewer issued code")
		}
		code, err := client.Pair(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		enroll(t, client, code.Code, os, "wrong", 401)
		token := enroll(t, client, code.Code, os, id, 200)
		enroll(t, client, code.Code, os, id, 401)
		return token
	}
	win, linux := bind("windows", "win"), bind("linux", "lin")
	enroll(t, client, config.EnrollmentToken, "windows", "win", 409)
	heartbeat(t, client, win, "linux", "win", "bad", "", 400)
	heartbeat(t, client, linux, "linux", "lin", "stale-linux", "", 200)
	heartbeat(t, client, win, "windows", "win", "win-session", "", 200)
	cmd := fleet.Command{IDs: []int64{1}, Type: "boot_system", Payload: fleet.Payload{Alias: "class", Mode: "restore"}}
	if err := client.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	type job struct {
		ID      int64
		Type    string
		Payload string `json:"payload_json"`
	}
	get := func(token, boot, kind string) int64 {
		t.Helper()
		var jobs []job
		call(t, client, token, "GET", "tasks?boot_id="+boot, "", 200, &jobs)
		if kind == "" && len(jobs) == 0 {
			return 0
		}
		if len(jobs) != 1 || jobs[0].Type != kind {
			t.Fatalf("want %s: %+v", kind, jobs)
		}
		return jobs[0].ID
	}
	get(linux, "stale-linux", "")
	get(win, "bad", "")
	id := get(win, "win-session", "enter_cloudos")
	get(win, "win-session", "")
	path := fmt.Sprintf("tasks/%d/progress", id)
	call(t, client, win, "POST", path, `{"status":"scheduled"}`, 200, nil)
	heartbeat(t, client, cloud, "cloudos", "cloudos", "cloud-first", "", 409)
	cancel()
	<-client.Done()
	client, err = Start(t.Context(), dir, config)
	if err != nil {
		t.Fatal(err)
	}
	heartbeat(t, client, cloud, "cloudos", "cloudos", "cloud-new", "", 200)
	get(cloud, "cloud-new", "boot_system")
	get(cloud, "cloud-new", "")
	call(t, client, win, "POST", path, `{"status":"success"}`, 409, nil)
	call(t, client, cloud, "POST", path, `{"status":"scheduled"}`, 200, nil)
	heartbeat(t, client, linux, "linux", "lin", "stale-linux", "", 409)
	proof := heartbeat(t, client, linux, "linux", "lin", "linux-new", "", 200)
	check := func(status string) {
		t.Helper()
		snapshot, err := client.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Terminals) != 1 || len(snapshot.Terminals[0].Bindings) != 3 || len(snapshot.Terminals[0].Systems) != 2 || snapshot.Terminals[0].InstanceID != "lin" || len(snapshot.Tasks) != 1 || snapshot.Tasks[0].Batch == "" || snapshot.Tasks[0].Status != status {
			t.Fatalf("%+v", snapshot)
		}
	}
	check("waiting_guest")
	if proof == "" {
		t.Fatal("no challenge")
	}
	heartbeat(t, client, linux, "linux", "lin", "linux-new", "wrong", 200)
	check("waiting_guest")
	heartbeat(t, client, linux, "linux", "lin", "linux-new", proof, 200)
	check("verified")
	cmd.Payload.Alias = "office"
	if err = client.Dispatch(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	get(linux, "linux-new", "enter_cloudos")
	heartbeat(t, client, cloud, "cloudos", "cloudos", "cloud-third", "", 200)
	get(cloud, "cloud-third", "boot_system")
	proof = heartbeat(t, client, win, "windows", "win", "win-new", "", 200)
	if proof == "" {
		t.Fatal("missing reverse challenge")
	}
	heartbeat(t, client, win, "windows", "win", "win-new", proof, 200)
	snapshot, err := client.Snapshot(t.Context())
	if err != nil || len(snapshot.Tasks) != 2 || snapshot.Tasks[0].Status != "verified" || snapshot.Tasks[0].Payload.InstanceID != "win" {
		t.Fatal(snapshot, err)
	}
	cmd.Payload.Alias = "class"
	if err = client.Dispatch(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	get(win, "win-new", "enter_cloudos")
	heartbeat(t, client, cloud, "cloudos", "cloudos", "cloud-fourth", "", 200)
	get(cloud, "cloud-fourth", "boot_system")
	heartbeat(t, client, win, "windows", "win", "wrong-instance", "", 200)
	if proof = heartbeat(t, client, linux, "linux", "lin", "too-late", "", 200); proof != "" {
		t.Fatal("late target revived interrupted task")
	}
	snapshot, err = client.Snapshot(t.Context())
	if err != nil || snapshot.Tasks[0].Status != "uncertain" {
		t.Fatal(snapshot, err)
	}
	if err := client.Revoke(t.Context(), fleet.PairRequest{ID: 1, OS: "linux", InstanceID: "lin"}); err != nil {
		t.Fatal(err)
	}
	call(t, client, linux, "GET", "tasks", "", 401, nil)
}

func TestMixedBatchAndTimeout(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:0"
	client, err := Start(t.Context(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[int64]string{}
	for id := int64(1); id <= 3; id++ {
		mac := fmt.Sprintf("02:00:00:00:00:0%d", id)
		instance := fmt.Sprintf("win%d", id)
		register := func(code, role, instance, os string) string {
			var response struct {
				Token string `json:"terminal_token"`
			}
			call(t, client, "", "POST", "register", marshal(map[string]string{"enrollment_token": code, "agent_mode": role, "instance_id": instance, "current_system": os, "name": "room", "mac": mac}), 200, &response)
			return response.Token
		}
		tokens[id] = register(cfg.EnrollmentToken, "cloudos", "cloudos", "cloudos")
		system := fleet.System{ID: instance, OS: "windows", Alias: "lab", Mode: "restore", Revision: "V1.2"}
		call(t, client, tokens[id], "POST", "heartbeat", marshal(beat{OS: "cloudos", Status: "online_cloudos", Instance: "cloudos", Boot: "first", Systems: []fleet.System{system}, Capabilities: []string{"boot_system", "shutdown"}}), 200, nil)
		if id == 3 {
			continue
		}
		code, err := client.Pair(t.Context(), fleet.PairRequest{ID: id, InstanceID: instance, OS: "windows"})
		if err != nil {
			t.Fatal(err)
		}
		register(code.Code, "guest", instance, "windows")
	}
	cmd := fleet.Command{Type: "boot_system", IDs: []int64{1, 2, 3}, Payload: fleet.Payload{Alias: "lab", Mode: "restore"}}
	if err = client.Dispatch(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	state, err := client.Snapshot(t.Context())
	if err != nil || len(state.Tasks) != 3 || state.Tasks[0].Status != "blocked" || state.Tasks[1].Batch != state.Tasks[2].Batch {
		t.Fatal(state, err)
	}
	for id := int64(1); id <= 2; id++ {
		var jobs []delivery
		call(t, client, tokens[id], "GET", "tasks?boot_id=first", "", 200, &jobs)
		var payload fleet.Payload
		if len(jobs) != 1 || json.Unmarshal([]byte(jobs[0].Payload), &payload) != nil || payload.InstanceID != fmt.Sprintf("win%d", id) {
			t.Fatal(jobs)
		}
	}
	if client.Resolve(t.Context(), 1, "cancel") == nil {
		t.Fatal("cancelled a delivered boot")
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE route SET expires=0`); err != nil {
		t.Fatal(err)
	}
	state, err = client.Snapshot(t.Context())
	if err != nil || state.Tasks[1].Status != "uncertain" {
		t.Fatal(state, err)
	}
	viewer, _ := New(client.URL, cfg.ViewerToken)
	if viewer.Resolve(t.Context(), 1, "acknowledge") == nil {
		t.Fatal("viewer unlocked")
	}
	if err = client.Resolve(t.Context(), 1, "acknowledge"); err != nil {
		t.Fatal(err)
	}
	if err = client.Dispatch(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	state, err = client.Snapshot(t.Context())
	if err != nil || state.Tasks[1].Status != "blocked" || state.Tasks[2].Status != "queued" {
		t.Fatal(state, err)
	}
	if err = client.Resolve(t.Context(), state.Tasks[2].ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	var jobs []delivery
	call(t, client, tokens[1], "GET", "tasks?boot_id=first", "", 200, &jobs)
	if len(jobs) > 0 {
		t.Fatal(jobs)
	}
}

func TestLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE terminal(id INTEGER PRIMARY KEY, mac TEXT UNIQUE,token TEXT UNIQUE,name TEXT,team TEXT,seen INTEGER,inventory TEXT,metrics TEXT);
 INSERT INTO terminal VALUES(72,'02:11:22:33:44:50',?,'original','room',0,'{}','{}')`, hash("old-credential"))
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:0"
	client, err := Start(t.Context(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	heartbeat(t, client, "old-credential", "windows", "", "", "", 200)
	if err = client.Dispatch(t.Context(), fleet.Command{Type: "enter_cloudos", IDs: []int64{72}}); err != nil {
		t.Fatal(err)
	}
	state, err := client.Snapshot(t.Context())
	if err != nil || len(state.Terminals) != 1 || state.Terminals[0].ID != 72 || state.Terminals[0].Group != "room" || state.Terminals[0].InstanceID != "legacy" || state.Tasks[0].Status != "blocked" {
		t.Fatal(state, err)
	}
}

func TestMixedPowerClaimAndRevoke(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:0"
	client, err := Start(t.Context(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cloud := enroll(t, client, cfg.EnrollmentToken, "cloudos", "cloudos", 200)
	heartbeat(t, client, cloud, "cloudos", "cloudos", "boot", "", 200)
	tokens := []string{cloud}
	for index, system := range []string{"windows", "linux"} {
		var reply struct {
			Token string `json:"terminal_token"`
		}
		call(t, client, "", "POST", "register", marshal(map[string]string{"enrollment_token": cfg.EnrollmentToken, "agent_mode": "guest", "instance_id": "room", "current_system": system, "name": "room", "mac": fmt.Sprintf("02:11:22:33:44:%02d", index)}), 200, &reply)
		call(t, client, reply.Token, "POST", "heartbeat", marshal(beat{OS: system, Status: "online_guest", Instance: "room", Boot: "boot", Capabilities: []string{"shutdown"}}), 200, nil)
		tokens = append(tokens, reply.Token)
	}
	cmd := fleet.Command{IDs: []int64{1, 2, 3}, Type: "shutdown", Payload: fleet.Payload{DelaySeconds: 60}}
	if err = client.Dispatch(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		var jobs []delivery
		call(t, client, token, "GET", "tasks?boot_id=boot", "", 200, &jobs)
		if len(jobs) != 1 || jobs[0].Type != "shutdown" {
			t.Fatal(jobs)
		}
		if client.Resolve(t.Context(), jobs[0].ID, "cancel") == nil {
			t.Fatal("cancelled delivered power operation")
		}
		path := fmt.Sprintf("tasks/%d/progress", jobs[0].ID)
		call(t, client, token, "GET", "tasks?boot_id=boot", "", 200, &jobs)
		if len(jobs) > 0 {
			t.Fatal("redelivered power task")
		}
		call(t, client, token, "POST", path, `{"status":"scheduled"}`, 200, nil)
	}
	request := fleet.PairRequest{ID: 1, InstanceID: "cloudos", OS: "cloudos"}
	if err = client.Revoke(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	code, err := client.Pair(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	next := enroll(t, client, code.Code, "cloudos", "cloudos", 200)
	heartbeat(t, client, next, "cloudos", "cloudos", "boot", "", 200)
	heartbeat(t, client, cloud, "cloudos", "cloudos", "boot", "", 401)
}

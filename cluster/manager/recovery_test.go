package manager

import (
	"fmt"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

func recoveryDevice(t *testing.T) (*Client, string, string) {
	t.Helper()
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
	heartbeat(t, client, cloud, "cloudos", "cloudos", "initial", "", 200)
	code, err := client.Pair(t.Context(), fleet.PairRequest{ID: 1, OS: "windows", InstanceID: "win"})
	if err != nil {
		t.Fatal(err)
	}
	return client, cloud, enroll(t, client, code.Code, "windows", "win", 200)
}

func TestInventoryBoundPairing(t *testing.T) {
	client, cloud, _ := recoveryDevice(t)
	items := make([]fleet.System, 128)
	for index := range items {
		items[index] = fleet.System{ID: fmt.Sprintf("guest%d", index), OS: "linux", Name: strings.Repeat("n", 220), Alias: "lab", Revision: "V1 r2", LineageID: strings.Repeat("a", 100), V0SHA256: hash("root"), ContentSHA256: hash("latest")}
	}
	report := func(list []fleet.System) {
		call(t, client, cloud, "POST", "heartbeat", marshal(beat{Instance: "cloudos", OS: "cloudos", Status: "online_cloudos", Boot: "initial", Systems: list}), 200, nil)
	}
	report(items)
	code, err := client.Pair(t.Context(), fleet.PairRequest{ID: 1, OS: "linux", InstanceID: "guest0"})
	if err != nil {
		t.Fatal(err)
	}
	report([]fleet.System{})
	enroll(t, client, code.Code, "linux", "guest0", 401)
	state, err := client.Snapshot(t.Context())
	if err != nil || state.Terminals[0].Systems == nil {
		t.Fatal("empty inventory", err)
	}
	if err = client.Revoke(t.Context(), fleet.PairRequest{ID: 1, OS: "cloudos", InstanceID: "cloudos"}); err != nil {
		t.Fatal(err)
	}
	state, err = client.Snapshot(t.Context())
	if err != nil || state.Terminals[0].Systems != nil {
		t.Fatal("revoked inventory", err)
	}
}

func TestUnexpectedRestartStopsHandoff(t *testing.T) {
	for _, kind := range []string{"enter_cloudos", "boot_system"} {
		t.Run(kind, func(t *testing.T) {
			client, cloud, win := recoveryDevice(t)
			cmd := fleet.Command{Type: kind, IDs: []int64{1}}
			token, os, instance := cloud, "cloudos", "cloudos"
			if kind == "enter_cloudos" {
				token, os, instance = win, "windows", "win"
				heartbeat(t, client, win, os, instance, "initial", "", 200)
			} else {
				cmd.Payload = fleet.Payload{Alias: "office", Mode: "restore"}
			}
			if err := client.Dispatch(t.Context(), cmd); err != nil {
				t.Fatal(err)
			}
			var jobs []delivery
			call(t, client, token, "GET", "tasks?boot_id=initial", "", 200, &jobs)
			if len(jobs) != 1 {
				t.Fatal(jobs)
			}
			heartbeat(t, client, token, os, instance, "initial", "", 200)
			before, err := client.Snapshot(t.Context())
			if err != nil || !strings.HasPrefix(before.Tasks[0].Status, "waiting_") {
				t.Fatal(before, err)
			}
			heartbeat(t, client, token, os, instance, "unexpected-reboot", "", 200)
			after, err := client.Snapshot(t.Context())
			if err != nil || after.Tasks[0].Status != "uncertain" || !strings.Contains(after.Tasks[0].Message, instance) {
				t.Fatal(after, err)
			}
			if err = client.Dispatch(t.Context(), cmd); err != nil {
				t.Fatal(err)
			}
			call(t, client, token, "GET", "tasks?boot_id=unexpected-reboot", "", 200, &jobs)
			if len(jobs) != 0 {
				t.Fatal(jobs)
			}
			heartbeat(t, client, cloud, "cloudos", "cloudos", "later", "", 200)
			heartbeat(t, client, win, "windows", "win", "later", "", 200)
			after, err = client.Snapshot(t.Context())
			if err != nil || after.Tasks[0].Status != "blocked" || after.Tasks[1].Status != "uncertain" {
				t.Fatal(after, err)
			}
		})
	}
}

func TestFrozenImageAndUncertainReceipt(t *testing.T) {
	client, cloud, _ := recoveryDevice(t)
	item := fleet.System{ID: "win", Alias: "office", OS: "windows", Revision: "V1 r2", Mode: "restore", LineageID: "lab", V0SHA256: strings.Repeat("a", 64), ContentSHA256: strings.Repeat("b", 64)}
	report := func(want int) {
		call(t, client, cloud, "POST", "heartbeat", marshal(beat{Instance: "cloudos", OS: "cloudos", Status: "online_cloudos", Boot: "initial", Capabilities: []string{"boot_system"}, Systems: []fleet.System{item}}), want, nil)
	}
	dispatch := func() {
		if err := client.Dispatch(t.Context(), fleet.Command{Type: "boot_system", IDs: []int64{1}, Payload: fleet.Payload{Alias: "office", Mode: "restore"}}); err != nil {
			t.Fatal(err)
		}
	}
	report(200)
	dispatch()
	item.ContentSHA256 = strings.Repeat("c", 64)
	report(200)
	var jobs []delivery
	call(t, client, cloud, "GET", "tasks?boot_id=initial", "", 200, &jobs)
	if len(jobs) != 0 {
		t.Fatal("changed content accepted", jobs)
	}
	item.BlockedReason = "未合并的更新"
	report(200)
	dispatch()
	state, err := client.Snapshot(t.Context())
	if err != nil || state.Tasks[0].Status != "blocked" || state.Tasks[1].Status != "blocked" {
		t.Fatal(state, err)
	}
	item.BlockedReason = ""
	report(200)
	dispatch()
	call(t, client, cloud, "GET", "tasks?boot_id=initial", "", 200, &jobs)
	if len(jobs) != 1 || !strings.Contains(jobs[0].Payload, item.ContentSHA256) {
		t.Fatal(jobs)
	}
	path := fmt.Sprintf("tasks/%d/progress", jobs[0].ID)
	call(t, client, cloud, "POST", path, `{"status":"uncertain","message":"提交回执丢失"}`, 200, nil)
	call(t, client, cloud, "POST", path, `{"status":"success"}`, 409, nil)
	item.ContentSHA256 = "bad"
	report(400)
}

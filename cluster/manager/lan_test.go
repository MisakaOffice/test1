package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestLANFrozenPreviewAndScopedDelivery(t *testing.T) {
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
	ctx := t.Context()
	tokens := map[int64]string{}
	eligible := false
	report := func(id int64, revision, boot string) {
		item := fleet.System{ID: fmt.Sprintf("lab%d", id), Alias: "lab", OS: "linux", Mode: "restore", Revision: revision, LineageID: "shared", V0SHA256: strings.Repeat("a", 64), ContentSHA256: hash(revision)}
		item.LANEligible = eligible
		call(t, client, tokens[id], "POST", "heartbeat", marshal(beat{Instance: "cloudos", OS: "cloudos", Status: "online_cloudos", Boot: boot, Capabilities: []string{"lan_prepare", "shutdown"}, Systems: []fleet.System{item}, LANStatus: "空闲"}), 200, nil)
	}
	for id := int64(1); id <= 3; id++ {
		var reply struct {
			Token string `json:"terminal_token"`
		}
		call(t, client, "", "POST", "register", marshal(map[string]string{"enrollment_token": cfg.EnrollmentToken, "agent_mode": "cloudos", "instance_id": "cloudos", "current_system": "cloudos", "name": "room", "mac": fmt.Sprintf("02:11:22:33:44:%02d", id)}), 200, &reply)
		tokens[id] = reply.Token
		report(id, "V1 r8", "a")
	}
	report(2, "V1 r2", "a")
	request := fleet.LANRequest{SourceID: 1, InstanceID: "lab1", IDs: []int64{2, 3}}
	viewer, _ := New(client.URL, cfg.ViewerToken)
	plan, err := viewer.PlanLAN(ctx, request)
	if err != nil || len(plan.Rows) != 3 || plan.Rows[0].State != "blocked" || plan.Rows[1].State != "blocked" {
		t.Fatal("ineligible system prepared", plan, err)
	}
	eligible = true
	report(1, "V1 r8", "a")
	report(2, "V1 r2", "a")
	plan, err = viewer.PlanLAN(ctx, request)
	if err != nil || len(plan.Rows) != 3 || plan.Rows[0].State != "ready" || plan.Rows[1].State != "ready" || plan.Rows[2].State != "blocked" || plan.Digest == "" {
		t.Fatal(plan, err)
	}
	if _, err = client.PrepareLAN(ctx, request); err == nil {
		t.Fatal("no preview digest")
	}
	request.Digest = plan.Digest
	if _, err = viewer.PrepareLAN(ctx, request); err == nil {
		t.Fatal("viewer dispatched")
	}
	report(2, "V1 r2", "b")
	if _, err = client.PrepareLAN(ctx, request); err == nil {
		t.Fatal("changed session")
	}
	next, err := client.PlanLAN(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Digest = next.Digest
	report(1, "V1 r9", "a")
	if _, err = client.PrepareLAN(ctx, request); err == nil {
		t.Fatal("changed source")
	}
	next, err = client.PlanLAN(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Digest = next.Digest
	report(3, "V1 r9", "a")
	next, err = client.PlanLAN(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Digest = next.Digest
	batch, err := client.PrepareLAN(ctx, request)
	if err != nil || batch.Batch == "" {
		t.Fatal(batch, err)
	}
	if _, err = client.PrepareLAN(ctx, request); err == nil {
		t.Fatal("replayed plan")
	}
	if err = client.Dispatch(ctx, fleet.Command{Type: "lan_sender", IDs: []int64{1}}); err == nil {
		t.Fatal("bypassed preview")
	}
	for id, boot := range map[int64]string{1: "a", 2: "b", 3: "a"} {
		var jobs []delivery
		call(t, client, tokens[id], "GET", "tasks?boot_id="+boot, "", 200, &jobs)
		if id == 3 {
			if len(jobs) != 0 {
				t.Fatal(jobs)
			}
			continue
		}
		var payload fleet.Payload
		if len(jobs) != 1 || jobs[0].Type != "lan_"+batch.Rows[id-1].Role || json.Unmarshal([]byte(jobs[0].Payload), &payload) != nil || payload.InstanceID != fmt.Sprintf("lab%d", id) {
			t.Fatal(jobs)
		}
		call(t, client, tokens[id], "POST", fmt.Sprintf("tasks/%d/progress", jobs[0].ID), `{"status":"success","message":"已进入同传模式"}`, 200, nil)
	}
	if _, err = client.PrepareLAN(ctx, request); err == nil {
		t.Fatal("reused successful plan")
	}
	state, err := client.Snapshot(ctx)
	if err != nil || state.Terminals[0].LANStatus != "空闲" || len(state.Tasks) != 2 || state.Tasks[0].Batch != batch.Batch {
		t.Fatal(state, err)
	}
}

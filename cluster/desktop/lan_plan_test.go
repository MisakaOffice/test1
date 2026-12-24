package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type lanRecorder struct {
	recorder
	plan               fleet.LANPlan
	planned, submitted fleet.LANRequest
}

func (client *lanRecorder) PlanLAN(_ context.Context, request fleet.LANRequest) (fleet.LANPlan, error) {
	client.planned = request
	return client.plan, nil
}

func (client *lanRecorder) PrepareLAN(_ context.Context, request fleet.LANRequest) (fleet.LANPlan, error) {
	client.submitted = request
	result := client.plan
	result.Batch = "batch-id"
	return result, nil
}

func lanSample(test *testing.T) (*desktop, *lanRecorder) {
	devices := imageSample()[:3]
	for index := range devices {
		devices[index].Online = true
		devices[index].Inventory.OS, devices[index].InstanceID = "cloudos", "cloudos"
	}
	devices[1].LANStatus = "接收端等待中"
	client := &lanRecorder{plan: fleet.LANPlan{Source: devices[0].Systems[0], Digest: "frozen-digest", Rows: []fleet.LANRow{
		{ID: 1, Role: "sender", State: "ready"},
		{ID: 2, Role: "receiver", State: "ready"},
		{ID: 3, Role: "receiver", State: "blocked", Reason: "接收端忙"},
	}}}
	app := newDesktop(test.Context(), "test")
	app.client, app.synced, app.page = client, time.Now(), "映像管理"
	app.data.Terminals = devices
	app.images.choose(app.images.inventory(devices)[0])
	app.images.selected[2], app.images.selected[3] = true, true
	return app, client
}

func TestLANReviewRejectsUnsafePlans(test *testing.T) {
	for _, change := range []func(*fleet.LANPlan){
		func(plan *fleet.LANPlan) { plan.Source.ID = "other" },
		func(plan *fleet.LANPlan) { plan.Source.Revision = "V1 r9" },
		func(plan *fleet.LANPlan) { plan.Source.ContentSHA256 = "changed" },
		func(plan *fleet.LANPlan) { plan.Digest = "" },
		func(plan *fleet.LANPlan) { plan.Rows[0].State = "blocked" },
		func(plan *fleet.LANPlan) { plan.Rows[1].State = "blocked" },
		func(plan *fleet.LANPlan) { plan.Rows[1].ID = 99 },
		func(plan *fleet.LANPlan) { plan.Rows[1].Role = "sender" },
		func(plan *fleet.LANPlan) { plan.Rows[2].ID = 2 },
	} {
		app, client := lanSample(test)
		request, err := app.lanRequest()
		if err != nil {
			test.Fatal(err)
		}
		change(&client.plan)
		if err := verifyLAN(request, app.images.source.system, client.plan); err == nil {
			test.Fatal("unsafe plan accepted", client.plan)
		}
	}
	app, _ := lanSample(test)
	app.data.Terminals[1].Inventory.OS = "windows"
	if _, err := app.lanRequest(); err == nil {
		test.Fatal("guest accepted for role preparation")
	}
	app, client := lanSample(test)
	request, err := app.lanRequest()
	if err != nil {
		test.Fatal(err)
	}
	request.Digest = "different-digest"
	if verifyLAN(request, app.images.source.system, client.plan) == nil {
		test.Fatal("digest mismatch accepted")
	}
	app.data.Terminals[2].Systems[0] = app.images.source.system
	if count := app.images.plan(app.data).groups["一班"].inCloud; count != 2 {
		test.Fatal("incorrect CloudOS count", count)
	}
}

func TestLANExplicitConfirmationAndDigest(test *testing.T) {
	app, client := lanSample(test)
	view := ui.NewTester(app.view, 820, 600)
	click := func(label string) {
		test.Helper()
		if err := view.Click(label); err != nil {
			test.Fatal(label, err, view.Texts())
		}
		deadline := time.Now().Add(time.Second)
		for app.busy && time.Now().Before(deadline) {
			view.Frame()
		}
		if app.busy {
			test.Fatal("request did not finish")
		}
	}
	if !view.HasText("接收端等待中") {
		test.Fatal(view.Texts())
	}
	click("准备同传角色")
	want := fleet.LANRequest{SourceID: 1, InstanceID: "win-00", IDs: []int64{2, 3}}
	if !reflect.DeepEqual(client.planned, want) || client.submitted.SourceID != 0 || !view.HasText("接收端忙") || !view.HasText("不发邀请") {
		test.Fatal(client.planned, view.Texts())
	}
	click("返回")
	if client.submitted.SourceID != 0 {
		test.Fatal("submitted on dismiss")
	}
	click("准备同传角色")
	click("我已核对源映像和接收端，仅准备角色")
	app.data.Terminals[0].Systems[0].Revision = "V1 r99"
	click("确认准备角色")
	if client.submitted.SourceID != 0 {
		test.Fatal("stale plan submitted")
	}
	click("返回")
	app.data.Terminals[0].Systems[0].Revision = "V1 r7"
	click("准备同传角色")
	click("我已核对源映像和接收端，仅准备角色")
	click("确认准备角色")
	want.Digest = "frozen-digest"
	if !reflect.DeepEqual(client.submitted, want) || !view.HasText("batch-id") || !view.HasText("未开始传输") {
		test.Fatal(client.submitted, view.Texts())
	}
}

package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestDecisionsRequireLocalConsent(test *testing.T) {
	for _, example := range []struct {
		decision                              string
		unavailable, launchFails, reportFails bool
		want                                  []string
		wantError                             bool
	}{
		{"accept", false, false, false, []string{"launch", "accept"}, false},
		{"reject", true, false, false, []string{"reject"}, false},
		{"end", true, false, false, []string{"end"}, false},
		{"accept", true, false, false, nil, true},
		{"accept", false, true, false, []string{"launch"}, true},
		{"accept", false, false, true, []string{"launch", "accept"}, true},
		{"auto", false, false, false, nil, true},
	} {
		var calls []string
		client := services{
			available: func() bool { return !example.unavailable },
			launch: func() error {
				calls = append(calls, "launch")
				if example.launchFails {
					return errors.New("launch failed")
				}
				return nil
			},
			respond: func(ctx context.Context, id int64, decision string) error {
				if id != 42 {
					test.Fatalf("wrong task %d", id)
				}
				calls = append(calls, decision)
				if example.reportFails {
					return errors.New("report failed")
				}
				return nil
			},
		}
		err := client.decide(test.Context(), 42, example.decision)
		if (err != nil) != example.wantError || !slices.Equal(calls, example.want) {
			test.Errorf("%+v: calls %v, error %v", example, calls, err)
		}
	}
}

func TestRefreshPreservesEditsAndDoesNotRepeatAlerts(test *testing.T) {
	state := desktop{}
	status := fleet.LocalStatus{ServerURL: "https://example.org", Terminal: fleet.Terminal{Name: "前台", Online: true}}
	status.Tasks = []fleet.Task{{ID: 5, Type: "notify", Status: "success", Payload: fleet.Payload{Message: "测试"}}}
	state.receive(status, nil)
	if state.draft.Name != "前台" || !state.online() {
		test.Fatal("first snapshot missing")
	}
	state.dirty = true
	state.draft.Name = "更改中"
	status.Tasks = append(status.Tasks, fleet.Task{ID: 6, Type: "notify", Status: "success"}, fleet.Task{ID: 7, Type: "reboot"})
	if alerts := state.receive(status, nil); len(alerts) != 1 || alerts[0].ID != 6 {
		test.Fatalf("alerts: %+v", alerts)
	}
	state.receive(fleet.LocalStatus{}, errors.New("offline"))
	if state.online() || state.draft.Name != "更改中" {
		test.Fatal("stale online status or lost draft")
	}
	if alerts := state.receive(status, nil); len(alerts) != 0 {
		test.Fatalf("repeated alerts: %+v", alerts)
	}
}

func TestActiveRequestsAreShownOnStartup(test *testing.T) {
	state := desktop{}
	status := fleet.LocalStatus{Tasks: []fleet.Task{
		{ID: 11, Type: "assist", Status: "running"},
		{ID: 10, Type: "assist", Status: "ended"},
		{ID: 9, Type: "notify", Status: "success"},
	}}
	if alerts := state.receive(status, nil); len(alerts) != 1 || alerts[0].ID != 11 {
		test.Fatalf("startup alerts: %+v", alerts)
	}
	if alerts := state.receive(status, nil); len(alerts) != 0 {
		test.Fatal("duplicate alert")
	}
}

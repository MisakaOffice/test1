package manager

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
)

func TestTaskWaitWakesAfterCommit(t *testing.T) {
	client, token, _ := recoveryDevice(t)
	req, err := http.NewRequestWithContext(t.Context(), "GET", client.URL+"/api/agent/tasks?boot_id=initial&wait=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	result := make(chan []delivery, 1)
	go func() {
		var jobs []delivery
		response, err := http.DefaultClient.Do(req)
		if err == nil {
			defer response.Body.Close()
			err = json.NewDecoder(response.Body).Decode(&jobs)
		}
		if err != nil {
			t.Error(err)
		}
		result <- jobs
	}()
	select {
	case <-result:
		t.Fatal("empty poll returned instead of waiting")
	case <-time.After(100 * time.Millisecond):
	}
	started := time.Now()
	if err := client.Dispatch(t.Context(), fleet.Command{IDs: []int64{1}, Type: "shutdown", Payload: fleet.Payload{DelaySeconds: 60}}); err != nil {
		t.Fatal(err)
	}
	select {
	case jobs := <-result:
		if len(jobs) != 1 || jobs[0].Type != "shutdown" || time.Since(started) >= time.Second {
			t.Fatal("slow or missing delivery", jobs, time.Since(started))
		}
	case <-time.After(time.Second):
		t.Fatal("dispatch did not wake the poll")
	}
	var again []delivery
	call(t, client, token, "GET", "tasks?boot_id=initial", "", 200, &again)
	if len(again) != 0 {
		t.Fatal("redelivery", again)
	}
}

func TestScheduledRebootNeedsFreshSession(t *testing.T) {
	client, token, _ := recoveryDevice(t)
	beat := beat{OS: "cloudos", Instance: "cloudos", Status: "online_cloudos", Boot: "initial", Capabilities: []string{"reboot", "fast_power"}}
	call(t, client, token, "POST", "heartbeat", marshal(beat), 200, nil)
	cmd := fleet.Command{IDs: []int64{1}, Type: "reboot", Payload: fleet.Payload{DelaySeconds: 3}}
	if err := client.Dispatch(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	var jobs []delivery
	call(t, client, token, "GET", "tasks?boot_id=initial", "", 200, &jobs)
	if len(jobs) != 1 {
		t.Fatal(jobs)
	}
	call(t, client, token, "POST", fmt.Sprintf("tasks/%d/progress", jobs[0].ID), `{"status":"scheduled"}`, 200, nil)
	for _, session := range []string{"initial", "fresh"} {
		beat.Boot = session
		call(t, client, token, "POST", "heartbeat", marshal(beat), 200, nil)
		state, err := client.Snapshot(t.Context())
		if err != nil || len(state.Tasks) != 1 {
			t.Fatal(state, err)
		}
		job := state.Tasks[0]
		if session == "initial" && job.Status != "scheduled" || session == "fresh" && (job.Status != "verified" || job.Progress != 100) {
			t.Fatal(session, job)
		}
	}
	device := deviceState{Terminal: fleet.Terminal{Online: true, InstanceID: "cloudos", Capabilities: []string{"reboot"}}}
	if _, status, _ := device.plan("reboot", &cmd.Payload); status != "blocked" {
		t.Fatal("legacy client received a short power timer")
	}
}

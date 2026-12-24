package agent

import (
	"testing"
)

func TestPowerTasksAreOptInAndValidated(t *testing.T) {
	for _, payload := range []string{`{}`, `{"delay_seconds":-1}`, `{"delay_seconds":61}`, `{"delay_seconds":3601}`, `{"delay_seconds":60,"exec":"unexpected"}`} {
		if _, err := powerDelay(Task{Type: "shutdown", PayloadJSON: payload}); err == nil {
			t.Fatal(payload)
		}
	}
	task := Task{Type: "reboot", PayloadJSON: `{"delay_seconds":60}`}
	if delay, err := powerDelay(task); err != nil || delay != 60 {
		t.Fatal(delay, err)
	}
	if result := powerTask(task, false); result.Status != "failed" {
		t.Fatal(result)
	}
}

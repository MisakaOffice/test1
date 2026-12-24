package fleet

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCommandWire(t *testing.T) {
	data, err := json.Marshal(Command{IDs: []int64{1}, Type: "shutdown", Payload: Payload{DelaySeconds: 60}})
	if err != nil || !strings.Contains(string(data), `"delay_seconds":60`) {
		t.Fatal(string(data), err)
	}
}

func TestInstanceWire(t *testing.T) {
	data, err := json.Marshal(Payload{InstanceID: "lab", Mode: "restore", Revision: "V1.3"})
	if err != nil || !strings.Contains(string(data), `"instance_id":"lab"`) {
		t.Fatal(string(data), err)
	}
	legacy, _ := json.Marshal(Payload{Message: "hello"})
	if string(legacy) != `{"message":"hello"}` {
		t.Fatal(string(legacy))
	}
}

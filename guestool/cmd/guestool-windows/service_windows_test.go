package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestServiceLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"http://localhost"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path   string
		states []uint32
		failed bool
	}{
		{path, []uint32{2, 4, 3, 1}, false},
		{path + ".missing", []uint32{2, 1}, true},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		var states []uint32
		err := runService(ctx, test.path, func(status serviceStatus) error {
			states = append(states, status.state)
			if status.state == 4 {
				if status.accepted != 5 {
					t.Error("service must accept stop and shutdown")
				}
				cancel()
			}
			if status.state == 1 && (status.exitCode != 0) != test.failed {
				t.Errorf("unexpected stop status: %+v", status)
			}
			return nil
		})
		cancel()
		if (err != nil) != test.failed || !slices.Equal(states, test.states) {
			t.Errorf("states=%v, error=%v", states, err)
		}
	}
}

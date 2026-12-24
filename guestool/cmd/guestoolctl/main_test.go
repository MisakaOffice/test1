package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestCommands(test *testing.T) {
	var decision string
	var taskID int64
	var saved fleet.Settings
	client := commands{
		status: func(context.Context) (fleet.LocalStatus, error) {
			return fleet.LocalStatus{Tasks: []fleet.Task{{ID: 7, Payload: fleet.Payload{Message: "notice"}}}, Logs: []string{"ready"}}, nil
		},
		respond: func(_ context.Context, id int64, value string) error {
			taskID, decision = id, value
			return nil
		},
		configure: func(_ context.Context, input fleet.Settings) error {
			saved = input
			return nil
		},
	}
	for _, op := range []string{"status", "tasks", "diagnostics", "accept", "reject", "end", "configure"} {
		var output bytes.Buffer
		args := []string{op}
		if op == "accept" || op == "reject" || op == "end" {
			args = append(args, "7")
		}
		if err := client.run(test.Context(), args, strings.NewReader(`{"enrollment_token":"secret"}`), &output); err != nil || strings.Contains(output.String(), "secret") {
			test.Fatalf("%s: invalid output or error", op)
		}
		switch op {
		case "accept", "reject", "end":
			if decision != op || taskID != 7 {
				test.Fatal("wrong decision")
			}
		case "configure":
			if saved.EnrollmentToken != "secret" {
				test.Fatal("missing settings from stdin")
			}
		case "diagnostics":
			if !strings.Contains(output.String(), "ready") || strings.Contains(output.String(), "notice") {
				test.Fatal("diagnostics should not contain task payloads")
			}
		default:
			if !strings.Contains(output.String(), "notice") {
				test.Fatal("missing task list")
			}
		}
	}
}

func TestNoCredentialEcho(test *testing.T) {
	client := commands{configure: func(context.Context, fleet.Settings) error { return errors.New("secret") }}
	for _, args := range [][]string{nil, {"exec", "secret"}, {"configure", "secret"}, {"accept", "secret"}, {"configure"}} {
		var output bytes.Buffer
		err := client.run(test.Context(), args, strings.NewReader(`{"enrollment_token":"secret"}`), &output)
		if err == nil || strings.Contains(err.Error()+output.String(), "secret") {
			test.Fatal("invalid arguments accepted or echoed")
		}
	}
}

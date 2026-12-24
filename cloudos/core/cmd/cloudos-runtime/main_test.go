package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRunRejectsUnknownCommandWithJSONError(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"not-a-command"}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("run() code = %d, want 2", code)
	}
	var response responseEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("stdout is not JSON: %v; output=%q", err, stdout.String())
	}
	if response.OK || !strings.Contains(response.Error.Message, "unknown command") {
		t.Fatalf("response = %+v, want JSON unknown-command error", response)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunRequiresArgumentsAndKeepsShellOutOfUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"inspect-qcow2"}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("run() code = %d, want 2", code)
	}
	var response responseEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("stdout is not JSON: %v; output=%q", err, stdout.String())
	}
	if response.OK || !strings.Contains(response.Error.Message, "requires") {
		t.Fatalf("response = %+v, want JSON argument error", response)
	}
	if strings.Contains(stdout.String(), "sh -c") || strings.Contains(stdout.String(), "bash -c") {
		t.Fatalf("usage leaked shell invocation: %q", stdout.String())
	}
}

func TestRunSuccessUsesVersionedProtocolAndStructuredResult(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"help"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("run() code = %d, want 0; output=%q", code, stdout.String())
	}
	var response struct {
		Protocol int    `json:"protocol"`
		OK       bool   `json:"ok"`
		Command  string `json:"command"`
		Result   struct {
			Commands []string `json:"commands"`
		} `json:"result"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("stdout is not JSON: %v; output=%q", err, stdout.String())
	}
	if response.Protocol != 1 || !response.OK || response.Command != "help" || len(response.Result.Commands) == 0 {
		t.Fatalf("response = %+v, want protocol 1 success with result", response)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

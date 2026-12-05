package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMutationCommandsFailClosed(t *testing.T) {
	for _, verb := range []string{"apply", "recover"} {
		var output bytes.Buffer
		err := run(context.Background(), []string{verb, "--target", "/dev/sda"}, &output)
		if err == nil || !strings.Contains(err.Error(), "disabled") || output.Len() != 0 {
			t.Fatalf("%s: output=%q error=%v", verb, output.String(), err)
		}
	}
}

func TestPreviewRejectsUnknownArguments(t *testing.T) {
	var output bytes.Buffer
	if err := run(context.Background(), []string{"preview", "--apply"}, &output); err == nil || output.Len() != 0 {
		t.Fatalf("unexpected success: %q, %v", output.String(), err)
	}
}

func TestRehearseRequiresExplicitDisposableFileAndWorkspace(t *testing.T) {
	var output bytes.Buffer
	if err := run(context.Background(), []string{"rehearse", "--help"}, &output); err != nil || !strings.Contains(output.String(), "--workspace") {
		t.Fatalf("output=%q error=%v", output.String(), err)
	}
	output.Reset()
	if err := run(context.Background(), []string{"rehearse", "--source", "/dev/sda.raw", "--workspace", "/tmp/new", "--use-all"}, &output); err == nil || !strings.Contains(err.Error(), "regular") || output.Len() != 0 {
		t.Fatalf("output=%q error=%v", output.String(), err)
	}
}

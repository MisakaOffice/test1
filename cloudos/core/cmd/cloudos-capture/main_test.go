package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/oscapture"
)

func TestCLIListsUnsupportedLinuxWithoutBootClaim(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), []string{"list"}, &out, &bytes.Buffer{}, func(context.Context) (oscapture.Inventory, error) {
		return oscapture.Inventory{Systems: []oscapture.System{{ID: "linux", Kind: "linux", Reason: "discovery only"}}, Targets: []oscapture.Target{}}, nil
	}, nil)
	var inventory oscapture.Inventory
	if err != nil || json.Unmarshal(out.Bytes(), &inventory) != nil || len(inventory.Systems) != 1 || inventory.Systems[0].CanExport || strings.Contains(out.String(), `"bootable":true`) {
		t.Fatalf("invalid inventory: %v %s", err, &out)
	}
}

func TestCLIExportRejectsMissingAndUnrecognizedOptions(t *testing.T) {
	for _, args := range [][]string{{"export"}, {"export", "--source-id", "s", "--target-id", "t", "--name", "test", "/dev/sda"}, {"export", "--source-path", "/dev/sda1"}} {
		if err := run(context.Background(), args, &bytes.Buffer{}, &bytes.Buffer{}, nil, nil); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
}

func TestCLIExportWritesOnlyFinalJSONToStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"export", "--source-id", "s", "--target-id", "t", "--name", "office"}, &stdout, &stderr, nil, func(_ context.Context, request oscapture.Request) (oscapture.Result, error) {
		request.Progress(oscapture.Progress{Event: "progress", Phase: "capture", Done: 1, Total: 2})
		return oscapture.Result{Event: "result", SourceID: request.SourceID, TargetID: request.TargetID, Name: request.Name}, nil
	})
	var result oscapture.Result
	if err != nil || json.Unmarshal(stdout.Bytes(), &result) != nil || result.Name != "office" || result.SourceID != "s" || result.TargetID != "t" || !strings.Contains(stderr.String(), `"event":"progress"`) {
		t.Fatalf("invalid export: %v stdout=%s stderr=%s", err, &stdout, &stderr)
	}
}

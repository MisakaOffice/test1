package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestMissingPackageAndBadRequestsNeverSucceed(t *testing.T) {
	for _, args := range [][]string{{"inspect", "--package-dir", filepath.Join(t.TempDir(), "missing")}, {"inspect", "--package-dir", "relative"}, {"service", "--apply"}, {"service", "--windows-root", "X:\\", "--handoff-esp", "nope"}, {"host-install"}} {
		var out bytes.Buffer
		if code := run(args, &out); code == 0 {
			t.Errorf("accepted %v", args)
		}
		var response struct {
			OK bool `json:"ok"`
		}
		if json.Unmarshal(out.Bytes(), &response) != nil || response.OK {
			t.Fatalf("invalid failure: %s", out.String())
		}
	}
}

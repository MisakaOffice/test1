package main

import (
	"io"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdxprep"
)

func TestCLIDefaultIsDryRun(t *testing.T) {
	config, err := parseArgs([]string{"approve-offline", "--esp", "S:"}, io.Discard)
	if err != nil || config.Apply || config.Operation != vhdxprep.ApproveOffline || config.ESP != "S:" {
		t.Fatalf("unexpected dry-run args: %+v, %v", config, err)
	}
}

func TestCLIRejectsUnknownActionsAndRawDiskArguments(t *testing.T) {
	for _, args := range [][]string{{"flatten"}, {"export", "--source", `\\.\PhysicalDrive0`}, {"register", "--", `P:\other.vhdx`}} {
		if _, err := parseArgs(args, io.Discard); err == nil {
			t.Fatalf("accepted unexpected arguments %v", args)
		}
	}
}

func TestProtectFactoryCacheCLIRequiresExplicitWriteMode(t *testing.T) {
	args := []string{"protect-factory-cache", "--cache", "P:", "--factory-profile", `R:\enrolled.json`, "--profile-sha256", "trusted-digest", "--backup-dir", `R:\Backup`}
	config, err := parseArgs(args, io.Discard)
	if err != nil || config.Operation != "protect-factory-cache" || config.Apply {
		t.Fatalf("expected dry-run: %+v, %v", config, err)
	}
}

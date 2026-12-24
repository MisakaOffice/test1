package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestListEmptyJSON(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"list"}, systemcatalog.Catalog{Dir: filepath.Join(t.TempDir(), "catalog")}, &output); err != nil {
		t.Fatal(err)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if string(result["schemaVersion"]) != "1" || string(result["defaultInstanceId"]) != `""` || string(result["systems"]) != "[]" {
		t.Fatalf("incorrect empty list API: %s", output.String())
	}
}

func TestRejectsUnscopedCommands(t *testing.T) {
	for _, args := range [][]string{
		{"delete"}, {"default"}, {"rename", "--name", "No target"}, {"rename", "--id", "example"},
		{"list", "extra"}, {"list", "--id", "other"}, {"delete", "--id", "../outside"},
		{"start", "--id", "other"}, {"enroll"},
	} {
		var output bytes.Buffer
		if err := run(args, systemcatalog.Catalog{Dir: filepath.Join(t.TempDir(), "catalog")}, &output); err == nil || output.Len() != 0 {
			t.Fatalf("accepted %q: %s, %v", args, output.String(), err)
		}
	}
}

func TestMutationsReturnCurrentSnapshotWithoutDeleteToken(t *testing.T) {
	catalog := systemcatalog.Catalog{Dir: filepath.Join(t.TempDir(), "catalog")}
	stage, directory, err := catalog.CreateStaging()
	if err != nil {
		t.Fatal(err)
	}
	base := []byte("fixture")
	if err := os.WriteFile(filepath.Join(directory, "base.img"), base, 0600); err != nil {
		t.Fatal(err)
	}
	instance, err := catalog.Enroll(systemcatalog.Enrollment{
		StagingID: stage, Name: "Original", OSType: "linux", Version: "Debian 12", LineageID: "sample",
		Artifacts: []systemcatalog.Artifact{{Role: systemcatalog.RoleV0, Name: "base.img", SHA256: fmt.Sprintf("%x", sha256.Sum256(base))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) systemcatalog.Snapshot {
		t.Helper()
		var output bytes.Buffer
		if err := run(args, catalog, &output); err != nil {
			t.Fatal(err)
		}
		var result systemcatalog.Snapshot
		if err := json.Unmarshal(output.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	id := instance.InstanceID
	var duplicate bytes.Buffer
	if err := run([]string{"delete", "--id", id, "--id", id}, catalog, &duplicate); err == nil || duplicate.Len() != 0 {
		t.Fatalf("accepted ambiguous delete flags: %q, %v", duplicate.String(), err)
	}
	if result := command("rename", "--id", id, "--name", "Renamed"); len(result.Systems) != 1 || result.Systems[0].Name != "Renamed" {
		t.Fatalf("incorrect rename receipt: %+v", result)
	}
	if result := command("default", "--id", id); result.DefaultInstanceID != id {
		t.Fatalf("incorrect default receipt: %+v", result)
	}
	if result := command("delete", "--id", id); result.DefaultInstanceID != "" || len(result.Systems) != 0 {
		t.Fatalf("incorrect delete receipt: %+v", result)
	}
}

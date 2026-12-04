package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestNativeLayoutProtocolAndNoArbitraryArguments(t *testing.T) {
	var output bytes.Buffer
	if code := run([]string{"native-layout", "--disk-gb", "128"}, &output, &output); code != 0 {
		t.Fatal(output.String())
	}
	var reply struct {
		OK     bool `json:"ok"`
		Result struct {
			Capacity   uint64 `json:"capacity_bytes"`
			Partitions []struct {
				Number int    `json:"number"`
				Size   uint64 `json:"size_bytes"`
				Role   string `json:"role"`
			} `json:"partitions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || !reply.OK || reply.Result.Capacity != 128000000000 || len(reply.Result.Partitions) != 4 || reply.Result.Partitions[2].Size != 12<<30 || reply.Result.Partitions[3].Role != "WINCACHE" {
		t.Fatalf("invalid layout: %s", output.Bytes())
	}
	for _, args := range [][]string{{"native-layout", "--disk-gb", "0"}, {"native-layout", "--disk-gb", "129"}, {"native-prepare", "--system-id", "../other"}, {"native-status", "--system-id", "ok", "--target-disk", "/dev/sda"}, {"native-data-create", "--size-gib", "8", "--owner", "another"}, {"native-data-create", "--size-gib", "0"}, {"native-reset", "--system-id", "ok", "--role", "arbitrary"}, {"native-start", "--system-id", "ok", "extra"}, {"native-publish", "--role", "guest", "--system-id", "lab", "--version", "initial", "--name", "new"}} {
		output.Reset()
		if got := run(args, &output, &output); got != 2 {
			t.Errorf("%q: exit=%d, %s", args, got, output.String())
		}
	}
}

func TestNativeUninstalledStatusIsNotBootable(t *testing.T) {
	var output bytes.Buffer
	if code := run([]string{"native-status", "--system-id", "imported"}, &output, &output); code != 0 {
		t.Fatal(output.String())
	}
	var reply struct {
		OK     bool `json:"ok"`
		Result struct {
			Status   string `json:"status"`
			BootNext bool   `json:"boot_next"`
			Ready    bool   `json:"ready"`
			Data     string `json:"data_state"`
			Reason   string `json:"reason"`
		} `json:"result"`
	}
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || !reply.OK || reply.Result.Status == "" || reply.Result.Reason == "" || reply.Result.Data != "unavailable" || reply.Result.BootNext || reply.Result.Ready {
		t.Fatalf("uninstalled system claimed boot readiness: %s", output.String())
	}
}

func TestNativeMaintenancePolicyDoesNotTrustTheSelectedRole(t *testing.T) {
	for _, role := range []string{"guest", "user", "admin"} {
		for _, command := range []string{"native-prepare", "native-reset", "native-snapshot", "native-publish"} {
			if !requiresNativeMaintenance(command, role) {
				t.Errorf("%s must require local maintenance authorization even for %s", command, role)
			}
		}
		if got := requiresNativeMaintenance("native-start", role); got != (role == "admin") {
			t.Errorf("maintenance required for %s start = %v", role, got)
		}
		if requiresNativeMaintenance("native-status", role) {
			t.Errorf("read-only %s status should not require maintenance", role)
		}
	}
	if requiresNativeMaintenance("native-data-create", "") || requiresNativeMaintenance("native-layout", "") {
		t.Fatal("layout previews and identity-bound personal disk creation are not maintenance operations")
	}
	if !requiresNativeMaintenance("unrecognized-write", "guest") {
		t.Fatal("unknown native operation should fail closed")
	}
}

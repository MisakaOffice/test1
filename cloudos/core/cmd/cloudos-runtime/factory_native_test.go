package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/desktop"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

const factoryProfileFixture = `{
    "schemaVersion":1,"systemId":"win10-ltsc","name":"Windows 10 LTSC 2021",
    "machineUuid":"564D1234-1234-1234-1234-123456789abc",
    "diskGuid":"0313444a-d8ce-4cb8-b616-07b1b6183d19",
    "espPartUuid":"db302048-ea15-45a1-94b7-6f78a931644d",
    "cachePartUuid":"55f34145-1418-4d61-800d-f72243ceaefd",
    "baseSha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    "blankSha256":"abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
}`

func TestFactoryRegistrationAcceptsOnlyTheSchema(t *testing.T) {
	t.Run("display name override", func(t *testing.T) {
		data, err := encodeFactoryNativeName("win10-ltsc", "教学 Windows")
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		if name, err := decodeFactoryNativeName(data, "win10-ltsc"); err != nil || name != "教学 Windows" {
			t.Fatalf("decode: %q, %v", name, err)
		}
		if _, err := decodeFactoryNativeName(data, "other"); err == nil {
			t.Fatal("name override for another system id was accepted")
		}
		for _, bad := range []string{"", " padded", "line\nbreak", strings.Repeat("x", 257)} {
			if _, err := encodeFactoryNativeName("win10-ltsc", bad); err == nil {
				t.Errorf("invalid name %q was accepted", bad)
			}
		}
		if _, err := decodeFactoryNativeName([]byte(`{"schemaVersion":1,"systemId":"win10-ltsc","name":"a","extra":1}`), "win10-ltsc"); err == nil {
			t.Fatal("unknown field was accepted")
		}
	})
	profile, err := decodeFactoryNativeProfile([]byte(factoryProfileFixture))
	if err != nil || profile.SystemID != "win10-ltsc" || profile.Name != "Windows 10 LTSC 2021" {
		t.Fatalf("valid profile: %+v, %v", profile, err)
	}
	for _, test := range []struct{ name, old, replacement string }{
		{"version", `"schemaVersion":1`, `"schemaVersion":2`},
		{"duplicate", `"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`},
		{"unknown", `"schemaVersion":1`, `"schemaVersion":1,"helper":"/tmp/helper"`},
		{"field spelling", `"machineUuid"`, `"machineUUID"`},
		{"system id", `"win10-ltsc"`, `"../win10"`},
		{"display name", `"Windows 10 LTSC 2021"`, `"Windows\n10"`},
		{"invalid machine", `564D1234-1234-1234-1234-123456789abc`, `00000000-0000-0000-0000-000000000000`},
		{"conflicting partition IDs", `55f34145-1418-4d61-800d-f72243ceaefd`, `DB302048-EA15-45A1-94B7-6F78A931644D`},
		{"invalid digest", `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`, `bad`},
		{"zero digest", `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`, strings.Repeat("0", 64)},
		{"identical digests", `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`, `abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789`},
		{"missing digest", ",\n    \"blankSha256\":\"abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789\"", ``},
		{"trailing data", "}", "}{}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := strings.Replace(factoryProfileFixture, test.old, test.replacement, 1)
			if input == factoryProfileFixture {
				t.Fatal("invalid test fixture replacement")
			}
			if _, err := decodeFactoryNativeProfile([]byte(input)); err == nil {
				t.Fatalf("accepted invalid profile: %s", input)
			}
		})
	}
}

func TestFactoryRegistrationNeverFallsBackWhenAnotherEntryExists(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries map[string]error
		want    string
		blocked bool
	}{
		{name: "absent"},
		{name: "legacy only", entries: map[string]error{volumeConfigPath: nil}, want: volumeConfigPath},
		{name: "factory only", entries: map[string]error{factoryNativeConfigPath: nil}, want: factoryNativeConfigPath},
		{name: "LAN first install ignores the unenrolled native seed", entries: map[string]error{lanFirstInstallPolicyPath: nil, nativeConfigPath: nil}},
		{name: "LAN first install never starts a conflicting legacy volume", entries: map[string]error{lanFirstInstallPolicyPath: nil, volumeConfigPath: nil}},
		{name: "LAN enrollment completed", entries: map[string]error{lanFirstInstallPolicyPath: nil, factoryNativeConfigPath: nil}, want: factoryNativeConfigPath},
		{name: "cannot establish absence of LAN first install policy", entries: map[string]error{lanFirstInstallPolicyPath: os.ErrPermission, nativeConfigPath: nil}, blocked: true},
		{name: "old native also present", entries: map[string]error{factoryNativeConfigPath: nil, nativeConfigPath: nil}, blocked: true},
		{name: "old volume also present", entries: map[string]error{factoryNativeConfigPath: nil, volumeConfigPath: nil}, blocked: true},
		{name: "cannot establish absence", entries: map[string]error{factoryNativeConfigPath: os.ErrPermission, volumeConfigPath: nil}, blocked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, err := selectDesktopRegistration(func(path string) (os.FileInfo, error) {
				if entry, present := test.entries[path]; present {
					return nil, entry
				}
				return nil, os.ErrNotExist
			})
			if path != test.want || (err != nil) != test.blocked {
				t.Fatalf("selected %q with error %v", path, err)
			}
		})
	}
}

func TestFactoryDiscoveryDoesNotDependOnLegacyInventory(t *testing.T) {
	profile, err := decodeFactoryNativeProfile([]byte(factoryProfileFixture))
	if err != nil {
		t.Fatal(err)
	}
	record := profile.systemRecord()
	legacy := func() (any, error) { t.Fatal("factory discovery queried the legacy inventory"); return nil, nil }
	result, err := discoverWithFactory(func() (*cloudosruntime.SystemRecord, error) { return &record, nil }, legacy)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var discovery struct{ Systems []cloudosruntime.SystemRecord }
	if err := json.Unmarshal(data, &discovery); err != nil || len(discovery.Systems) != 1 ||
		discovery.Systems[0].ID != profile.SystemID || discovery.Systems[0].Name != profile.Name ||
		discovery.Systems[0].MaterializationMode != "factory-native" || strings.Contains(string(data), profile.BaseSHA256) {
		t.Fatalf("invalid factory discovery: %s, %v", data, err)
	}
	conflict := errors.New("conflicting desktop registrations")
	if _, err := discoverWithFactory(func() (*cloudosruntime.SystemRecord, error) { return nil, conflict }, legacy); !errors.Is(err, conflict) {
		t.Fatalf("discovery did not report the profile error: %v", err)
	}
}

func TestFactoryHelperCommandAcceptsOnlyFixedVerbs(t *testing.T) {
	for _, verb := range []string{"status", "protocol", "keep-v2", "restore-v2", "baseline-status", "baseline-boot-status", "baseline-start", "baseline-update", "baseline-resume", "baseline-publish", "baseline-discard", "baseline-rollback", "baseline-repair", "baseline-reclaim-orphans", "baseline-compact-base", "baseline-compact-base-rollback"} {
		cmd, err := factoryNativeCommand(context.Background(), verb)
		if err != nil || cmd.Path != "/usr/local/libexec/cloudos-factory-native" || !slices.Equal(cmd.Args, []string{cmd.Path, verb}) ||
			!slices.Equal(cmd.Env, []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}) || cmd.Dir != "/" {
			t.Fatalf("unexpected helper invocation: %+v, %v", cmd, err)
		}
	}
	for _, verb := range []string{"", "keep", "restore", "seal", "reboot", "winpe", "restore --target /dev/sda", "status; reboot", "baseline-init", "baseline-start-v2", "baseline-repair-v2", "repair", "baseline-reclaim"} {
		if _, err := factoryNativeCommand(context.Background(), verb); err == nil {
			t.Errorf("accepted unsafe helper verb %q", verb)
		}
	}
}

func TestFactoryMigrationMarkersFailClosed(t *testing.T) {
	for _, test := range []struct {
		name, marker     string
		accessErr        error
		versioned, fails bool
	}{
		{name: "legacy"},
		{name: "catalog", marker: baseline.CatalogName, versioned: true},
		{name: "key without catalog", marker: "baseline-catalog.key", versioned: true, fails: true},
		{name: "unreadable catalog", marker: baseline.CatalogName, accessErr: os.ErrPermission, versioned: true, fails: true},
		{name: "unreadable key", marker: "baseline-catalog.key", accessErr: os.ErrPermission, versioned: true, fails: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			lstat := func(path string) (os.FileInfo, error) {
				if filepath.Dir(path) != dir {
					t.Fatalf("unexpected marker lookup %q", path)
				}
				if filepath.Base(path) == test.marker {
					return nil, test.accessErr
				}
				return nil, os.ErrNotExist
			}
			versioned, err := factoryBaselineState(dir, lstat)
			if versioned != test.versioned || (err != nil) != test.fails {
				t.Fatalf("versioned=%t, err=%v", versioned, err)
			}
		})
	}
}

func TestFactoryMigrationMarkerPreventsLegacyRegistrationFallback(t *testing.T) {
	for _, marker := range []string{baseline.CatalogName, "baseline-catalog.key"} {
		selected, err := selectDesktopRegistration(func(path string) (os.FileInfo, error) {
			if path == nativeConfigPath || filepath.Base(path) == marker {
				return nil, nil
			}
			return nil, os.ErrNotExist
		})
		if err == nil || selected != "" {
			t.Fatalf("fell back to %q with %q present: %v", selected, marker, err)
		}
	}
}

func TestFactoryVersionedHandoffPersistsOnlyBootActions(t *testing.T) {
	dir := t.TempDir()
	for _, verb := range []string{"baseline-start", "baseline-update", "baseline-resume", "baseline-repair"} {
		entry := []byte(`{"schemaVersion":3,"action":"` + verb + `","bootNext":"00AF"}`)
		if err := persistFactoryHandoff(dir, verb, entry); err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadFile(filepath.Join(dir, "last-"+verb+".json"))
		if err != nil || !bytes.Equal(saved, append(entry, '\n')) {
			t.Fatalf("missing %s receipt: %q, %v", verb, saved, err)
		}
	}
	for _, verb := range []string{"baseline-status", "baseline-publish", "baseline-discard", "baseline-rollback", "baseline-init", "baseline-reclaim-orphans"} {
		if err := persistFactoryHandoff(dir, verb, []byte(`{}`)); err == nil {
			t.Fatalf("accepted non-boot audit %q", verb)
		}
	}
	if err := persistFactoryHandoff("", "baseline-start", []byte(`{}`)); err == nil {
		t.Fatal("accepted empty audit directory")
	}
}

func TestFactoryRepairHandoffIsConsumedOnce(t *testing.T) {
	dir := t.TempDir()
	if taken, err := takeFactoryRepairHandoff(dir); taken || err != nil {
		t.Fatalf("empty directory: taken=%t, err=%v", taken, err)
	}
	if taken, err := takeFactoryRepairHandoff(""); taken || err != nil {
		t.Fatalf("missing directory: taken=%t, err=%v", taken, err)
	}
	if err := os.WriteFile(filepath.Join(dir, factoryRepairHistoryName), []byte("old\n"), 0600); err != nil {
		t.Fatal(err)
	}
	entry := []byte(`{"schemaVersion":4,"action":"baseline-repair","verification":"repair-handoff","bootNext":"00AF"}`)
	if err := persistFactoryHandoff(dir, "baseline-repair", entry); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDOS_FLEET_INVENTORY", "1")
	for range 2 {
		if pending, err := takeFactoryRepairHandoff(dir); !pending || err != nil {
			t.Fatal("inventory lost the pending repair", err)
		}
	}
	t.Setenv("CLOUDOS_FLEET_INVENTORY", "")
	if taken, err := takeFactoryRepairHandoff(dir); !taken || err != nil {
		t.Fatalf("handoff not consumed: taken=%t, err=%v", taken, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, factoryRepairHandoffName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("handoff record still present: %v", err)
	}
	history, err := os.ReadFile(filepath.Join(dir, factoryRepairHistoryName))
	if err != nil || !bytes.Equal(history, append(entry, '\n')) {
		t.Fatalf("history not replaced: %q, %v", history, err)
	}
	if taken, err := takeFactoryRepairHandoff(dir); taken || err != nil {
		t.Fatalf("handoff consumed twice: taken=%t, err=%v", taken, err)
	}
}

const factoryProtocolFixture = `{"handoffSchemaVersion":2,"handoffVerification":"sealed-metadata"}`

func TestFactoryHelperProtocolGateRunsBeforeMutation(t *testing.T) {
	probeErr := errors.New("unrecognized command from v5")
	for _, test := range []struct {
		name, verb, protocol string
		probeErr             error
		want                 []string
	}{
		{"legacy-restore", "restore", "", probeErr, []string{"protocol"}},
		{"legacy-keep", "keep", "", probeErr, []string{"protocol"}},
		{"unsupported-version", "restore", strings.Replace(factoryProtocolFixture, ":2", ":1", 1), nil, []string{"protocol"}},
		{"wrong-verification", "keep", strings.Replace(factoryProtocolFixture, "sealed-metadata", "offline-chain", 1), nil, []string{"protocol"}},
		{"malformed", "restore", factoryProtocolFixture + `{}`, nil, []string{"protocol"}},
		{"alias", "restore", strings.Replace(factoryProtocolFixture, "handoffSchemaVersion", "HandoffSchemaVersion", 1), nil, []string{"protocol"}},
		{"duplicate", "restore", strings.Replace(factoryProtocolFixture, ":2", `:2,"handoffSchemaVersion":2`, 1), nil, []string{"protocol"}},
		{"oversize", "restore", strings.Repeat(" ", maxFactoryHelperOutput) + factoryProtocolFixture, nil, []string{"protocol"}},
		{"restore", "restore", factoryProtocolFixture, nil, []string{"protocol", "restore-v2"}},
		{"keep", "keep", factoryProtocolFixture, nil, []string{"protocol", "keep-v2"}},
		{"status", "status", "", probeErr, []string{"status"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls []string
			_, err := runFactoryHelperProtocol(test.verb, func(command string) ([]byte, error) {
				calls = append(calls, command)
				if command == "protocol" {
					return []byte(test.protocol), test.probeErr
				}
				return nil, nil
			})
			wantOK := len(test.want) == 2 || test.verb == "status"
			if (err == nil) != wantOK || !slices.Equal(calls, test.want) {
				t.Fatalf("protocol calls %v, error %v; want %v, success %t", calls, err, test.want, wantOK)
			}
		})
	}
}

const factoryStatusFixture = `{"schemaVersion":1,"systemId":"win10-ltsc","name":"Windows 10 LTSC 2021","mode":"status","verification":"identity","windowsBoot":"00AB","cacheBusy":false}`

const factorySealFixture = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const factorySealField = `,"sealGeneration":"` + factorySealFixture + `"`
const factoryRestoreFixture = `{"schemaVersion":2,"systemId":"win10-ltsc","name":"Windows 10 LTSC 2021","mode":"restore","verification":"sealed-metadata","windowsBoot":"00AB","bootNext":"00AB","cacheBusy":false,"recovery":"recovery-564d1234-1234-1234-1234-123456789abc.vhdx"` + factorySealField + `}`
const factoryLegacyRestoreFixture = `{"schemaVersion":1,"systemId":"win10-ltsc","name":"Windows 10 LTSC 2021","mode":"restore","verification":"offline-chain","windowsBoot":"00AB","bootNext":"00AB","cacheBusy":false,"recovery":"recovery-564d1234-1234-1234-1234-123456789abc.vhdx"}`

var factoryAuditTime = time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)

func TestFactoryHelperStatusIsNotReadyWithPendingBootOrBusyCache(t *testing.T) {
	for _, test := range []struct {
		payload string
		ready   bool
	}{
		{factoryStatusFixture, true},
		{strings.Replace(factoryStatusFixture, `"cacheBusy":false`, `"cacheBusy":true`, 1), false},
		{strings.Replace(factoryStatusFixture, `"cacheBusy":false`, `"cacheBusy":false,"bootNext":"00AB"`, 1), false},
		{strings.Replace(factoryStatusFixture, `"schemaVersion":1`, `"schemaVersion":2`, 1), false},
		{strings.Replace(factoryStatusFixture, `"identity"`, `"sealed-metadata"`, 1), false},
		{strings.TrimSuffix(factoryStatusFixture, "}") + factorySealField + `}`, false},
		{strings.TrimSuffix(factoryStatusFixture, "}") + `,"sealGeneration":null}`, false},
	} {
		audit := func([]byte) error { t.Fatal("status must not log a boot transaction"); return nil }
		err := acceptFactoryHelperResult("win10-ltsc", "status", []byte(test.payload), factoryAuditTime, audit)
		if (err == nil) != test.ready {
			t.Fatalf("status payload %s: %v", test.payload, err)
		}
	}
}

func TestFactoryHelperAuditsOnlyVerifiedHandoffs(t *testing.T) {
	recovery := "recovery-564d1234-1234-1234-1234-123456789abc.vhdx"
	keep := strings.Replace(strings.Replace(factoryRestoreFixture, `"restore"`, `"keep"`, 1), `,"recovery":"`+recovery+`"`, "", 1)
	for _, test := range []struct{ mode, input, want string }{
		{"restore", factoryRestoreFixture, `{"schemaVersion":2,"event":"boot-handoff-verified","recordedAt":"2026-12-04T11:00:00Z","systemId":"win10-ltsc","mode":"restore","recovery":"` + recovery + `","bootNext":"00AB","verification":"sealed-metadata"` + factorySealField + `}`},
		{"keep", keep, `{"schemaVersion":2,"event":"boot-handoff-verified","recordedAt":"2026-12-04T11:00:00Z","systemId":"win10-ltsc","mode":"keep","bootNext":"00AB","verification":"sealed-metadata"` + factorySealField + `}`},
	} {
		var entries []string
		audit := func(data []byte) error { entries = append(entries, string(data)); return nil }
		if err := acceptFactoryHelperResult("win10-ltsc", test.mode, []byte(test.input), factoryAuditTime, audit); err != nil || !slices.Equal(entries, []string{test.want}) {
			t.Fatalf("%s audit: %v, %v", test.mode, entries, err)
		}
	}
	for _, invalid := range []string{
		"", factoryLegacyRestoreFixture, factoryRestoreFixture + `{}`, strings.Repeat(" ", 4097) + factoryRestoreFixture,
		strings.Replace(factoryRestoreFixture, `"bootNext":"00AB"`, `"bootNext":"00AC"`, 1),
		strings.Replace(factoryRestoreFixture, `"bootNext":"00AB"`, `"BootNext":"00AB","bootNext":"00AB"`, 1),
		strings.Replace(factoryRestoreFixture, `"bootNext":"00AB"`, `"bootNext":""`, 1),
		strings.Replace(factoryRestoreFixture, `"windowsBoot":"00AB"`, `"windowsBoot":"00ab"`, 1),
		strings.Replace(factoryRestoreFixture, `"cacheBusy":false`, `"cacheBusy":true`, 1),
		strings.Replace(factoryRestoreFixture, `"systemId":"win10-ltsc"`, `"systemId":"other"`, 1),
		strings.Replace(factoryRestoreFixture, `"restore"`, `"keep"`, 1),
		strings.Replace(factoryRestoreFixture, `"sealed-metadata"`, `"identity"`, 1),
		strings.Replace(factoryRestoreFixture, `"sealed-metadata"`, `"offline-chain"`, 1),
		strings.Replace(factoryRestoreFixture, `"schemaVersion":2`, `"schemaVersion":1`, 1),
		strings.Replace(factoryRestoreFixture, factorySealField, "", 1),
		strings.Replace(factoryRestoreFixture, factorySealField, `,"sealGeneration":null`, 1),
		strings.Replace(factoryRestoreFixture, factorySealField, `,"sealGeneration":123`, 1),
		strings.Replace(factoryRestoreFixture, factorySealFixture, strings.ToUpper(factorySealFixture), 1),
		strings.Replace(factoryRestoreFixture, factorySealFixture, factorySealFixture[1:], 1),
		strings.Replace(factoryRestoreFixture, factorySealFixture, "g"+factorySealFixture[1:], 1),
		strings.Replace(factoryRestoreFixture, factorySealField, factorySealField+factorySealField, 1),
		strings.Replace(factoryRestoreFixture, `,"recovery":"`+recovery+`"`, "", 1),
		strings.Replace(factoryRestoreFixture, recovery, `../../active.vhdx`, 1),
		strings.Replace(factoryRestoreFixture, recovery, `recovery-\nforged.vhdx`, 1),
	} {
		audit := func([]byte) error { t.Fatal("unsafe audit entry"); return nil }
		if err := acceptFactoryHelperResult("win10-ltsc", "restore", []byte(invalid), factoryAuditTime, audit); err == nil {
			t.Fatalf("accepted unverified helper result: %.420q", invalid)
		}
	}
	journalErr := errors.New("journal is unavailable")
	if err := acceptFactoryHelperResult("win10-ltsc", "restore", []byte(factoryRestoreFixture), factoryAuditTime, func([]byte) error { return journalErr }); !errors.Is(err, journalErr) {
		t.Fatalf("lost the audit failure: %v", err)
	}
}

func TestFactoryHelperAuditSurvivesModeChangesWithoutOverwritingOtherMode(t *testing.T) {
	dir := t.TempDir()
	recovery := "recovery-564d1234-1234-1234-1234-123456789abc.vhdx"
	keep := strings.Replace(strings.Replace(factoryRestoreFixture, `"restore"`, `"keep"`, 1), `,"recovery":"`+recovery+`"`, "", 1)
	for _, test := range []struct{ mode, payload string }{
		{"restore", factoryRestoreFixture},
		{"keep", keep},
		{"keep", strings.ReplaceAll(keep, "00AB", "00AC")},
	} {
		err := acceptFactoryHelperResult("win10-ltsc", test.mode, []byte(test.payload), factoryAuditTime, func(data []byte) error {
			return persistFactoryHandoff(dir, test.mode, data)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 || entries[0].Name() != "last-keep.json" || entries[1].Name() != "last-restore.json" {
		t.Fatalf("audit files: %v, %v", entries, err)
	}
	for _, test := range []struct{ mode, bootNext, recovery string }{{"keep", "00AC", ""}, {"restore", "00AB", recovery}} {
		data, err := os.ReadFile(filepath.Join(dir, "last-"+test.mode+".json"))
		var saved struct {
			SchemaVersion                                          int
			Mode, BootNext, Recovery, Verification, SealGeneration string
		}
		if err != nil || json.Unmarshal(data, &saved) != nil || saved.Mode != test.mode || saved.BootNext != test.bootNext || saved.Recovery != test.recovery ||
			saved.SchemaVersion != 2 || saved.Verification != "sealed-metadata" || saved.SealGeneration != factorySealFixture {
			t.Fatalf("persisted audit: %s, %v", data, err)
		}
	}
}

func TestFactoryDesktopCLIUsesExistingModeAndStartCommands(t *testing.T) {
	var calls []string
	controller := desktop.FactoryController{
		Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "fixture-factory-seal",
		RunHelper: func(_ context.Context, verb string) error { calls = append(calls, verb); return nil },
		Reboot:    func(context.Context) error { calls = append(calls, "reboot"); return nil },
	}
	installed := func(ctx context.Context, system string, req desktop.Request, _ desktop.Progress) (desktop.Reply, error) {
		if system != controller.SystemID {
			t.Fatalf("wrong system passed to registered desktop: %s", system)
		}
		return controller.Do(ctx, req)
	}
	for _, args := range [][]string{
		{"desktop-mode", "--system-id", "win10-ltsc", "--mode", "restore", "--snapshot", "factory-baseline"},
		{"desktop-start", "--system-id", "win10-ltsc"},
	} {
		var stdout, stderr bytes.Buffer
		code := runWithDesktop(args, &stdout, &stderr, installed)
		var envelope struct {
			Protocol int
			OK       bool
			Result   desktop.Reply
		}
		if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil || code != 0 || envelope.Protocol != 1 || !envelope.OK ||
			!envelope.Result.Ready || envelope.Result.Baseline != "factory-baseline" || envelope.Result.CanSnapshot || stderr.Len() != 0 {
			t.Fatalf("%v: exit %d, output %s, stderr %s, error %v", args, code, &stdout, &stderr, err)
		}
	}
	if !slices.Equal(calls, []string{"status", "restore", "reboot"}) {
		t.Fatalf("unexpected helper/reboot sequence: %v", calls)
	}
}

func TestFactoryDesktopCLIWaitsForAuditedHandoffWithoutLeakingIt(t *testing.T) {
	for _, test := range []struct {
		name, payload string
		auditFails    bool
		want          []string
	}{
		{"sealed", factoryRestoreFixture, false, []string{"status", "restore", "audit", "reboot"}},
		{"failed-audit", factoryRestoreFixture, true, []string{"status", "restore", "audit"}},
		{"downgrade", factoryLegacyRestoreFixture, false, []string{"status", "restore"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var events []string
			controller := desktop.FactoryController{
				Directory: t.TempDir(), SystemID: "win10-ltsc", Binding: "fixture-factory-seal",
				RunHelper: func(_ context.Context, verb string) error {
					events = append(events, verb)
					if verb == "status" {
						return acceptFactoryHelperResult("win10-ltsc", verb, []byte(factoryStatusFixture), factoryAuditTime, nil)
					}
					return acceptFactoryHelperResult("win10-ltsc", verb, []byte(test.payload), factoryAuditTime, func([]byte) error {
						events = append(events, "audit")
						if test.auditFails {
							return errors.New("audit could not be persisted")
						}
						return nil
					})
				},
				Reboot: func(context.Context) error { events = append(events, "reboot"); return nil },
			}
			if _, err := controller.Do(context.Background(), desktop.Request{Action: "desktop-mode", Mode: "restore", Snapshot: desktop.FactoryBaselineID}); err != nil {
				t.Fatal(err)
			}
			installed := func(ctx context.Context, _ string, req desktop.Request, _ desktop.Progress) (desktop.Reply, error) {
				return controller.Do(ctx, req)
			}
			var stdout, stderr bytes.Buffer
			code := runWithDesktop([]string{"desktop-start", "--system-id", "win10-ltsc"}, &stdout, &stderr, installed)
			wantOK := test.want[len(test.want)-1] == "reboot"
			var envelope responseEnvelope
			if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil || envelope.OK != wantOK || (code == 0) != wantOK ||
				!slices.Equal(events, test.want) || stderr.Len() != 0 || strings.Contains(stdout.String(), "recovery-") ||
				strings.Contains(stdout.String(), "00AB") || strings.Contains(stdout.String(), factorySealFixture) {
				t.Fatalf("exit %d, events %v, stdout %s, stderr %s, decode %v", code, events, &stdout, &stderr, err)
			}
		})
	}
}

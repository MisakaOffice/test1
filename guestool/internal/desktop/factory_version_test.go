package desktop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"clouddesktop/guestool/internal/factorynative"
)

func TestReleaseReceiptIsBoundToPublishedSlot(t *testing.T) {
	withRelease := func(generation int, fields string) []byte {
		version, previous := "V0", ""
		if generation != 0 {
			previous = "V1"
		}
		return fmt.Appendf(nil, `{"schemaVersion":4,"systemId":"lab","action":"baseline-status","version":%q,"draft":false,"previous":%q,"publishedGeneration":%d,"verification":"authenticated-catalog"%s}`, version, previous, generation, fields)
	}
	id := strings.Repeat("a", 64)
	metadata := fmt.Sprintf(`,"publishedRevision":3,"publishedReleaseId":%q`, id)
	result, err := decodeVersionReceipt(withRelease(19, metadata), "lab", "baseline-status")
	if err != nil || result.PublishedRevision != 3 || result.PublishedReleaseID != id || result.Version != "V0" {
		t.Fatalf("published release was lost after switching to V0: %+v, %v", result, err)
	}
	for _, invalid := range [][]byte{
		withRelease(0, metadata),
		withRelease(19, `,"publishedRevision":3`),
		withRelease(19, strings.Replace(metadata, id, strings.ToUpper(id), 1)),
		withRelease(19, strings.Replace(metadata, `:3`, `:0`, 1)),
	} {
		if _, err := decodeVersionReceipt(invalid, "lab", "baseline-status"); err == nil {
			t.Fatalf("accepted invalid release receipt: %s", invalid)
		}
	}
}

func versionFixture(verb, version, previous string, draft bool, generation ...uint64) []byte {
	verification, boot := "sealed-metadata", ""
	var published uint64
	if version == "V1" || previous == "V1" {
		published = 1
	}
	if len(generation) != 0 {
		published = generation[0]
	}
	switch verb {
	case "baseline-status":
		verification = "authenticated-catalog"
	case "baseline-publish":
		verification = "offline-chain"
	case "baseline-start", "baseline-update", "baseline-resume":
		bootSlot := version
		if verb != "baseline-start" && published != 0 {
			bootSlot = "V1"
		}
		boot = fmt.Sprintf(`,"bootNext":"00AF","bootSlot":%q`, bootSlot)
	}
	return fmt.Appendf(nil, `{"schemaVersion":4,"systemId":"lab","action":%q,"version":%q,"draft":%t,"previous":%q,"publishedGeneration":%d,"verification":%q%s}`,
		verb, version, draft, previous, published, verification, boot)
}

func TestVersionedFactoryOperations(t *testing.T) {
	for _, test := range []struct {
		operation, before, after, previous string
		beforeDraft, afterDraft, boots     bool
	}{
		{"status", "V1", "V1", "V0", true, true, false},
		{"start", "V1", "V1", "V0", true, true, true},
		{"update", "V0", "V0", "V1", false, true, true},
		{"resume", "V0", "V0", "V1", true, true, true},
		{"publish", "V1", "V1", "V0", true, false, false},
		{"discard", "V1", "V1", "V0", true, false, false},
		{"rollback", "V1", "V0", "V1", true, true, false},
		{"rollback", "V0", "V1", "V0", true, true, false},
	} {
		t.Run(test.operation, func(t *testing.T) {
			var calls []string
			verb := "baseline-" + test.operation
			controller := FactoryController{
				SystemID: "lab", Binding: "profile", Versioned: true,
				RunHelper: func(context.Context, string) error { t.Fatal("legacy helper called"); return nil },
				RunVersionHelper: func(_ context.Context, command string) ([]byte, error) {
					calls = append(calls, command)
					if command == "baseline-status" && command != verb {
						previous := "V0"
						if test.before == "V0" {
							previous = "V1"
						}
						return versionFixture(command, test.before, previous, test.beforeDraft), nil
					}
					if command == "baseline-publish" {
						return versionFixture(command, test.after, test.previous, test.afterDraft, 4), nil
					}
					return versionFixture(command, test.after, test.previous, test.afterDraft), nil
				},
				PersistVersionHandoff: func(command string, entry []byte) error {
					calls = append(calls, "persist:"+command)
					if !strings.Contains(string(entry), `"bootNext":"00AF"`) {
						t.Fatalf("invalid persisted receipt: %s", entry)
					}
					return nil
				},
				Reboot: func(context.Context) error { calls = append(calls, "reboot"); return nil },
			}
			request := Request{Action: "desktop-" + test.operation}
			var want []string
			if test.operation == "start" {
				want = append(want, "baseline-status")
			} else if test.operation != "status" {
				request = Request{Action: "desktop-image", Operation: test.operation}
				want = append(want, "baseline-status")
			}
			want = append(want, verb)
			if test.boots {
				want = append(want, "persist:"+verb, "reboot")
			}
			reply, err := controller.Do(t.Context(), request)
			if err != nil || !slices.Equal(calls, want) || !reply.Ready || reply.Mode != "restore" || reply.Baseline != FactoryBaselineID ||
				reply.CanSnapshot || reply.Snapshots == nil || len(reply.Snapshots) != 0 || reply.FactoryBaseline == nil ||
				reply.FactoryBaseline.ID != FactoryBaselineID || reply.FactoryBaseline.Name != test.after || reply.ImageUpdates == nil ||
				!reply.ImageUpdates.UpdateWorkflowNoGrant || !reply.ImageUpdates.DebugNoGrant ||
				reply.ImageUpdates.Version != test.after || reply.ImageUpdates.Previous != test.previous || reply.ImageUpdates.Draft != test.afterDraft {
				t.Fatalf("reply=%+v, err=%v, calls=%v; want %v", reply, err, calls, want)
			}
		})
	}
}

func TestImageActionsStillValidateStateAndReceipt(t *testing.T) {
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			return versionFixture(verb, "V0", "", false), nil
		},
		Reboot:                func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
		PersistVersionHandoff: func(string, []byte) error { t.Fatal("invalid receipt persisted"); return nil },
	}
	status, err := ctl.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || status.ImageUpdates == nil || !status.ImageUpdates.DebugNoGrant {
		t.Fatal(status, err)
	}
	for _, action := range []string{"resume", "update", "rollback"} {
		if _, err := ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: action}); err == nil {
			t.Fatalf("accepted invalid state or receipt: %s", action)
		}
	}
	ctl.RunVersionHelper = func(_ context.Context, verb string) ([]byte, error) {
		return versionFixture(verb, "V0", "", verb == "baseline-status"), nil
	}
	if _, err := ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: "discard"}); err != nil {
		t.Fatal(err)
	}
}

func TestVersionedFactoryBlocksLegacyAndInvalidStateRequests(t *testing.T) {
	controller := FactoryController{
		SystemID: "lab", Binding: "profile", Versioned: true,
		RunHelper: func(context.Context, string) error { t.Fatal("legacy helper called"); return nil },
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			if verb != "baseline-status" {
				t.Fatalf("unexpected mutation %q", verb)
			}
			return versionFixture(verb, "V1", "V0", false), nil
		},
		PersistVersionHandoff: func(string, []byte) error { t.Fatal("unexpected persistence"); return nil },
		Reboot:                func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	for _, request := range []Request{
		{Action: "desktop-mode", Mode: "keep"}, {Action: "desktop-mode", Mode: "restore", Snapshot: FactoryBaselineID},
		{Action: "desktop-create", Name: "snapshot"}, {Action: "desktop-rollback", Snapshot: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	} {
		if _, err := controller.Do(t.Context(), request); err == nil {
			t.Fatalf("accepted legacy request %+v", request)
		}
	}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-image", Operation: "resume"}); err == nil {
		t.Fatal("resumed missing draft")
	}
	controller.Versioned = false
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-image", Operation: "update"}); err == nil {
		t.Fatal("image update allowed before migration")
	}
}

func TestVersionedFactoryRequiresStrictDurableBootReceipt(t *testing.T) {
	valid := string(versionFixture("baseline-start", "V0", "", false))
	for name, receipt := range map[string]string{
		"legacy":               strings.Replace(valid, `"schemaVersion":4`, `"schemaVersion":3`, 1),
		"action":               strings.Replace(valid, "baseline-start", "baseline-update", 1),
		"system":               strings.Replace(valid, `"lab"`, `"other"`, 1),
		"boot":                 strings.Replace(valid, "00AF", "0xAF", 1),
		"no boot":              strings.Replace(valid, `,"bootNext":"00AF"`, "", 1),
		"wrong boot slot":      strings.Replace(valid, `"bootSlot":"V0"`, `"bootSlot":"V1"`, 1),
		"verification":         strings.Replace(valid, "sealed-metadata", "identity", 1),
		"null draft":           strings.Replace(valid, `"draft":false`, `"draft":null`, 1),
		"missing previous":     strings.Replace(valid, `,"previous":""`, "", 1),
		"wrong case":           strings.Replace(valid, `"previous"`, `"Previous"`, 1),
		"noncanonical version": strings.Replace(valid, "V0", "V00", 1),
		"unexpected parent":    strings.Replace(valid, `"previous":""`, `"previous":"V1"`, 1),
		"duplicate":            valid[:len(valid)-1] + `,"draft":false}`,
		"unknown":              valid[:len(valid)-1] + `,"windowsBoot":"00AF"}`,
		"trailing":             valid + `{}`,
		"oversize":             valid + strings.Repeat(" ", 4096),
		"persistence failure":  valid,
	} {
		t.Run(name, func(t *testing.T) {
			controller := FactoryController{
				SystemID: "lab", Binding: "profile", Versioned: true,
				RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
					if verb == "baseline-status" {
						return versionFixture(verb, "V0", "", false), nil
					}
					return []byte(receipt), nil
				},
				PersistVersionHandoff: func(string, []byte) error {
					if receipt != valid {
						t.Fatal("persisted invalid receipt")
					}
					return errors.New("fsync failed")
				},
				Reboot: func(context.Context) error { t.Fatal("reboot without durable verified receipt"); return nil },
			}
			if _, err := controller.Do(t.Context(), Request{Action: "desktop-start"}); err == nil {
				t.Fatal("unsafe boot succeeded")
			}
		})
	}
}

func TestVersionedFactoryNeverFallsBackIfHelperCannotSpeakV3(t *testing.T) {
	var calls []string
	legacy := errors.New("unknown baseline command")
	controller := FactoryController{
		SystemID: "lab", Binding: "profile", Versioned: true,
		RunHelper: func(context.Context, string) error { t.Fatal("fell back to legacy helper"); return nil },
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			calls = append(calls, verb)
			return nil, legacy
		},
		PersistVersionHandoff: func(string, []byte) error { t.Fatal("persisted failed handoff"); return nil },
		Reboot:                func(context.Context) error { t.Fatal("rebooted after failed handoff"); return nil },
	}
	reply, err := controller.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || reply.Ready || reply.Mode != "restore" || reply.Reason == "" || reply.ImageUpdates != nil {
		t.Fatalf("unexpected unavailable status: %+v, %v", reply, err)
	}
	for _, request := range []Request{{Action: "desktop-start"}, {Action: "desktop-image", Operation: "update"}} {
		if _, err := controller.Do(t.Context(), request); !errors.Is(err, legacy) {
			t.Fatalf("%+v: %v", request, err)
		}
	}
	if !slices.Equal(calls, []string{"baseline-status", "baseline-status", "baseline-status"}) {
		t.Fatalf("unexpected helper calls: %v", calls)
	}
}

func TestDesktopPublicationRequiresFreshPhysicalGeneration(t *testing.T) {
	before, err := decodeVersionReceipt(versionFixture("baseline-status", "V0", "V1", true, 9), "lab", "baseline-status")
	if err != nil {
		t.Fatal(err)
	}
	for _, generation := range []uint64{8, 9, 11} {
		after, err := decodeVersionReceipt(versionFixture("baseline-publish", "V1", "V0", false, generation), "lab", "baseline-publish")
		if err != nil || matchesImageResult("baseline-publish", before, after) != (generation == 11) {
			t.Fatalf("generation %d: %v", generation, err)
		}
	}
	if matchesImageResult("baseline-publish", before, factorynative.VersionResult{Version: "V2", Previous: "V1"}) {
		t.Fatal("physical version leaked to desktop slots")
	}
}

func TestVersionReceiptRejectsUnexpectedMaintenanceState(t *testing.T) {
	for _, receipt := range []struct{ verb, data string }{
		{"baseline-publish", string(versionFixture("baseline-publish", "V1", "V0", true))},
		{"baseline-discard", string(versionFixture("baseline-discard", "V1", "V0", true))},
		{"baseline-update", string(versionFixture("baseline-update", "V1", "V0", false))},
		{"baseline-status", strings.TrimSuffix(string(versionFixture("baseline-status", "V0", "", false)), "}") + `,"bootNext":""}`},
		{"baseline-rollback", strings.TrimSuffix(string(versionFixture("baseline-rollback", "V0", "", false)), "}") + `,"bootNext":"00AF"}`},
	} {
		if _, err := decodeVersionReceipt([]byte(receipt.data), "lab", receipt.verb); err == nil {
			t.Fatalf("accepted inconsistent %s receipt: %s", receipt.verb, receipt.data)
		}
	}
}

package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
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
	case "baseline-status", "baseline-boot-status":
		verification = "authenticated-catalog"
	case "baseline-publish", "baseline-persist-publish", "baseline-compact-base", "baseline-compact-base-rollback":
		verification = "offline-chain"
	case "baseline-repair":
		verification = "repair-handoff"
		bootSlot := "V0"
		if published != 0 {
			bootSlot = "V1"
		}
		boot = fmt.Sprintf(`,"bootNext":"00AF","bootSlot":%q`, bootSlot)
	case "baseline-start", "baseline-update", "baseline-resume", "baseline-persist", "baseline-persist-resume":
		bootSlot := version
		if (verb == "baseline-update" || verb == "baseline-resume") && published != 0 {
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
					if (command == "baseline-status" || command == "baseline-boot-status") && command != verb {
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
				want = append(want, "baseline-boot-status")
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

const storageFixture = `"storage":{"cacheTotalBytes":500000000000,"cacheFreeBytes":120000000000,"baseBytes":30000000000,"activeBytes":12000000000,"publishedBytes":45000000000,"reclaimableBytes":8000000000,"orphanBytes":2000000000}`

func withFields(receipt []byte, extra string) []byte {
	return []byte(strings.TrimSuffix(string(receipt), "}") + "," + extra + "}")
}

func TestVersionedFactoryStatusPassesStorageThrough(t *testing.T) {
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			return withFields(versionFixture(verb, "V1", "V0", false), storageFixture), nil
		},
		Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	reply, err := ctl.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || reply.ImageUpdates == nil || reply.ImageUpdates.Reclaimed != nil {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
	want := &StorageSummary{CacheTotalBytes: 500000000000, CacheFreeBytes: 120000000000, BaseBytes: 30000000000, ActiveBytes: 12000000000,
		PublishedBytes: 45000000000, ReclaimableBytes: 8000000000, OrphanBytes: 2000000000}
	if got := reply.ImageUpdates.Storage; got == nil || *got != *want {
		t.Fatalf("storage=%+v want %+v", got, want)
	}
	for _, bad := range []string{
		`"storage":{"cacheTotalBytes":1,"cacheFreeBytes":2,"baseBytes":0,"activeBytes":0,"publishedBytes":0,"reclaimableBytes":0,"orphanBytes":0}`,
		`"storage":{"cacheTotalBytes":-1,"cacheFreeBytes":0,"baseBytes":0,"activeBytes":0,"publishedBytes":0,"reclaimableBytes":0,"orphanBytes":0}`,
		`"storage":{"cacheTotalBytes":1,"cacheFreeBytes":0,"baseBytes":0,"activeBytes":0,"publishedBytes":0,"reclaimableBytes":0,"orphanBytes":0,"extra":1}`,
		`"storage":null`,
	} {
		if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-status", "V1", "V0", false), bad), "lab", "baseline-status"); err == nil {
			t.Fatalf("accepted invalid storage block: %s", bad)
		}
	}
	if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-discard", "V1", "V0", false), storageFixture), "lab", "baseline-discard"); err == nil {
		t.Fatal("storage accepted outside baseline-status")
	}
}

func TestVersionedFactoryStatusPassesStorageWarningThrough(t *testing.T) {
	const warning = `"storageWarning":"WINCACHE needs one Windows boot to replay its NTFS journal"`
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			return withFields(versionFixture(verb, "V1", "V0", false), warning), nil
		},
		Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	reply, err := ctl.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || reply.ImageUpdates == nil || reply.ImageUpdates.Storage != nil ||
		reply.ImageUpdates.StorageWarning != "WINCACHE needs one Windows boot to replay its NTFS journal" {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
	for _, bad := range []string{
		storageFixture + "," + warning,
		`"storageWarning":"` + strings.Repeat("x", 401) + `"`,
		`"storageWarning":null`,
	} {
		if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-status", "V1", "V0", false), bad), "lab", "baseline-status"); err == nil {
			t.Fatalf("accepted invalid storage warning: %.80s", bad)
		}
	}
	if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-discard", "V1", "V0", false), warning), "lab", "baseline-discard"); err == nil {
		t.Fatal("storageWarning accepted outside baseline-status")
	}
}

func TestVersionedFactoryReclaimsOrphans(t *testing.T) {
	testVersionedFactoryReclaimsOrphans(t)
}

func TestVersionedFactoryCompactsTheBaseDisk(t *testing.T) {
	const fixedStorage = `"storage":{"cacheTotalBytes":500000000000,"cacheFreeBytes":120000000000,"baseBytes":30000000000,"activeBytes":12000000000,"publishedBytes":45000000000,"reclaimableBytes":0,"orphanBytes":0,"baseDynamic":false,"baseVirtualBytes":38000000000,"baseCompactEstimateBytes":20000000000}`
	var calls []string
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			calls = append(calls, verb)
			if verb == "baseline-status" {
				return withFields(versionFixture(verb, "V1", "V0", false), fixedStorage), nil
			}
			return withFields(versionFixture(verb, "V1", "V0", false), `"compactedBytes":20000000000`), nil
		},
		Reboot:                func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
		PersistVersionHandoff: func(string, []byte) error { t.Fatal("compact-base must not persist a handoff"); return nil },
	}
	reply, err := ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: "compact-base"})
	if err != nil || !slices.Equal(calls, []string{"baseline-status", "baseline-compact-base"}) || !reply.Ready || reply.ImageUpdates == nil ||
		reply.ImageUpdates.CompactedBytes != 20000000000 || reply.ImageUpdates.Reclaimed != nil {
		t.Fatalf("reply=%+v calls=%v err=%v", reply, calls, err)
	}
	status, err := ctl.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || status.ImageUpdates == nil || status.ImageUpdates.Storage == nil || status.ImageUpdates.Storage.BaseDynamic ||
		status.ImageUpdates.Storage.BaseCompactEstimateBytes != 20000000000 || status.ImageUpdates.Storage.BaseVirtualBytes != 38000000000 {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	dynamic := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			if verb != "baseline-status" {
				t.Fatalf("unexpected helper verb %s", verb)
			}
			return withFields(versionFixture(verb, "V1", "V0", false), strings.Replace(fixedStorage, `"baseDynamic":false,"baseVirtualBytes":38000000000,"baseCompactEstimateBytes":20000000000`, `"baseDynamic":true,"baseVirtualBytes":38000000000`, 1)), nil
		},
		Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	if _, err := dynamic.Do(t.Context(), Request{Action: "desktop-image", Operation: "compact-base"}); err == nil {
		t.Fatal("compact-base accepted on a dynamic base")
	}
	for _, bad := range []string{
		`"compactedBytes":null`,
		`"compactedBytes":2000000000000000000000`,
		`"compactedBytes":10,"reclaimedBytes":10`,
	} {
		if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-compact-base", "V1", "V0", false), bad), "lab", "baseline-compact-base"); err == nil {
			t.Fatalf("accepted invalid compact receipt: %.80s", bad)
		}
	}
	if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-discard", "V1", "V0", false), `"compactedBytes":10`), "lab", "baseline-discard"); err == nil {
		t.Fatal("compactedBytes accepted outside baseline-compact-base")
	}
	if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-status", "V1", "V0", false), strings.Replace(fixedStorage, `"baseDynamic":false`, `"baseDynamic":true`, 1)), "lab", "baseline-status"); err == nil {
		t.Fatal("dynamic base with a compact estimate accepted")
	}
	if _, err := decodeVersionReceipt(versionFixture("baseline-compact-base-rollback", "V1", "V0", false), "lab", "baseline-compact-base-rollback"); err != nil {
		t.Fatal(err)
	}
}

func testVersionedFactoryReclaimsOrphans(t *testing.T) {
	var calls []string
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			calls = append(calls, verb)
			if verb == "baseline-status" {
				return withFields(versionFixture(verb, "V1", "V0", false), storageFixture), nil
			}
			return withFields(versionFixture(verb, "V1", "V0", false), `"reclaimedFiles":["retired-3.vhdx","recovery-2.vhdx"],"reclaimedBytes":10000000000,"skippedFiles":["retired-4.vhdx"]`), nil
		},
		Reboot:                func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
		PersistVersionHandoff: func(string, []byte) error { t.Fatal("reclaim must not persist a handoff"); return nil },
	}
	reply, err := ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: "reclaim"})
	if err != nil || !slices.Equal(calls, []string{"baseline-status", "baseline-reclaim-orphans"}) || !reply.Ready || reply.ImageUpdates == nil ||
		reply.ImageUpdates.Version != "V1" || reply.ImageUpdates.Draft || reply.ImageUpdates.Storage != nil {
		t.Fatalf("reply=%+v err=%v calls=%v", reply, err, calls)
	}
	got := reply.ImageUpdates.Reclaimed
	if got == nil || got.Bytes != 10000000000 || !slices.Equal(got.Files, []string{"retired-3.vhdx", "recovery-2.vhdx"}) || !slices.Equal(got.Skipped, []string{"retired-4.vhdx"}) {
		t.Fatalf("reclaimed=%+v", got)
	}
	if !(Request{Action: "desktop-image", Operation: "reclaim"}).Valid() {
		t.Fatal("reclaim request rejected")
	}
	body, _ := json.Marshal(reply.ImageUpdates)
	if !strings.Contains(string(body), `"reclaimed":{"files":["retired-3.vhdx","recovery-2.vhdx"],"bytes":10000000000,"skipped":["retired-4.vhdx"]}`) {
		t.Fatalf("unexpected reclaimed encoding: %s", body)
	}

	// Empty report: arrays are never null on the wire.
	ctl.RunVersionHelper = func(_ context.Context, verb string) ([]byte, error) {
		return versionFixture(verb, "V1", "V0", false), nil
	}
	reply, err = ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: "reclaim"})
	if err != nil || reply.ImageUpdates == nil || reply.ImageUpdates.Reclaimed == nil {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
	if body, _ = json.Marshal(reply.ImageUpdates.Reclaimed); string(body) != `{"files":[],"bytes":0,"skipped":[]}` {
		t.Fatalf("unexpected empty reclaimed encoding: %s", body)
	}

	for _, bad := range []string{
		`"reclaimedFiles":["../etc/passwd"],"reclaimedBytes":1`,
		`"reclaimedFiles":[],"reclaimedBytes":1`,
		`"reclaimedFiles":["a.vhdx"],"reclaimedBytes":-1`,
		`"reclaimedFiles":"a.vhdx"`,
		`"skippedFiles":[1]`,
		`"bootNext":"00AF"`,
	} {
		if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-reclaim-orphans", "V1", "V0", false), bad), "lab", "baseline-reclaim-orphans"); err == nil {
			t.Fatalf("accepted invalid reclaim receipt: %s", bad)
		}
	}
	if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-discard", "V1", "V0", false), `"reclaimedBytes":1`), "lab", "baseline-discard"); err == nil {
		t.Fatal("reclaim fields accepted outside baseline-reclaim-orphans")
	}
}

func TestVersionedFactoryReclaimRejectsDraftAndMismatch(t *testing.T) {
	var calls []string
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			calls = append(calls, verb)
			return versionFixture(verb, "V1", "V0", true), nil
		},
		Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil },
	}
	_, err := ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: "reclaim"})
	if err == nil || !strings.Contains(err.Error(), "有更新草稿时不能清理空间") || !slices.Equal(calls, []string{"baseline-status"}) {
		t.Fatalf("err=%v calls=%v", err, calls)
	}
	ctl.RunVersionHelper = func(_ context.Context, verb string) ([]byte, error) {
		if verb == "baseline-status" {
			return versionFixture(verb, "V1", "V0", false), nil
		}
		return versionFixture(verb, "V0", "V1", false), nil
	}
	if _, err := ctl.Do(t.Context(), Request{Action: "desktop-image", Operation: "reclaim"}); err == nil || !strings.Contains(err.Error(), "与操作前状态不符") {
		t.Fatalf("accepted mismatched reclaim receipt: %v", err)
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
		{Action: "desktop-mode", Mode: "restore", Snapshot: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		{Action: "desktop-create", Name: "snapshot"}, {Action: "desktop-rollback", Snapshot: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	} {
		if _, err := controller.Do(t.Context(), request); err == nil {
			t.Fatalf("accepted legacy request %+v", request)
		}
	}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-mode", Mode: "keep"}); err == nil {
		t.Fatal("keep policy accepted without a state directory")
	}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-image", Operation: "resume"}); err == nil {
		t.Fatal("resumed missing draft")
	}
	controller.Versioned = false
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-image", Operation: "update"}); err == nil {
		t.Fatal("image update allowed before migration")
	}
}

func TestVersionedFactoryKeepPolicyPersistsWithoutDraft(t *testing.T) {
	var calls []string
	persistent := false
	controller := FactoryController{
		Directory: t.TempDir(), SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, command string) ([]byte, error) {
			calls = append(calls, command)
			switch command {
			case "baseline-persist", "baseline-persist-resume":
				persistent = true
			case "baseline-persist-discard":
				persistent = false
			}
			fixture := versionFixture(command, "V1", "V0", false)
			if persistent {
				fixture = withFields(fixture, `"persistent":true`)
			}
			return fixture, nil
		},
		PersistVersionHandoff: func(command string, _ []byte) error { calls = append(calls, "persist:"+command); return nil },
		Reboot:                func(context.Context) error { calls = append(calls, "reboot"); return nil },
	}
	ctx := t.Context()
	status, err := controller.Do(ctx, Request{Action: "desktop-status"})
	if err != nil || status.Mode != "restore" || !status.Ready {
		t.Fatalf("initial status: %+v, %v", status, err)
	}
	kept, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: "keep"})
	if err != nil || kept.Mode != "keep" || !kept.Ready || kept.ImageUpdates == nil || kept.ImageUpdates.Draft {
		t.Fatalf("keep reply: %+v, %v", kept, err)
	}
	if !slices.Equal(calls, []string{"baseline-status", "baseline-status"}) {
		t.Fatalf("keep must not touch the image or reboot: %v", calls)
	}
	calls = nil
	started, err := controller.Do(ctx, Request{Action: "desktop-start"})
	if err != nil || started.Mode != "keep" || started.ImageUpdates.Draft || !started.ImageUpdates.Persistent ||
		!slices.Equal(calls, []string{"baseline-boot-status", "baseline-persist", "persist:baseline-persist", "reboot"}) {
		t.Fatalf("first keep start: %+v, %v, calls=%v", started, err, calls)
	}
	calls = nil
	if started, err = controller.Do(ctx, Request{Action: "desktop-start"}); err != nil || started.Mode != "keep" ||
		!slices.Equal(calls, []string{"baseline-boot-status", "baseline-persist-resume", "persist:baseline-persist-resume", "reboot"}) {
		t.Fatalf("second keep start: %+v, %v, calls=%v", started, err, calls)
	}
	reopened := controller
	if status, err = reopened.Do(ctx, Request{Action: "desktop-status"}); err != nil || status.Mode != "keep" {
		t.Fatalf("keep policy not persisted: %+v, %v", status, err)
	}
	calls = nil
	if _, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: "restore", Snapshot: FactoryBaselineID}); err == nil || !slices.Equal(calls, []string{"baseline-status"}) {
		t.Fatal("silent restore accepted", calls, err)
	}
	for _, operation := range []string{"discard", "publish", "resume", "update", "rollback"} {
		if _, err := controller.Do(ctx, Request{Action: "desktop-image", Operation: operation}); err == nil {
			t.Fatal("allowed draft action against persistent layer", operation)
		}
	}
	if restored, err := controller.Do(ctx, Request{Action: "desktop-image", Operation: "persist-discard"}); err != nil || restored.Mode != "restore" || restored.ImageUpdates.Persistent || restored.ImageUpdates.Draft {
		t.Fatal(restored, err)
	}
	calls = nil
	if started, err = controller.Do(ctx, Request{Action: "desktop-start"}); err != nil || started.Mode != "restore" ||
		!slices.Equal(calls, []string{"baseline-boot-status", "baseline-start", "persist:baseline-start", "reboot"}) {
		t.Fatalf("restore start: %+v, %v, calls=%v", started, err, calls)
	}
	if _, err := controller.Do(ctx, Request{Action: "desktop-mode", Mode: "restore", Snapshot: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}); err == nil {
		t.Fatal("accepted a snapshot restore target on a two-slot system")
	}
}

func TestPersistentPublishFailureKeepsLayerAndReconcilesPolicy(t *testing.T) {
	persistent, reject := true, true
	revision := uint64(1)
	controller := FactoryController{Directory: t.TempDir(), SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			if verb == "baseline-persist-publish" {
				if reject {
					return nil, errors.New("not clean")
				}
				persistent = false
				revision++
			} else if verb != "baseline-status" {
				t.Fatal(verb)
			}
			result := versionFixture(verb, "V1", "V0", false, revision)
			result = withFields(result, fmt.Sprintf(`"publishedRevision":%d,"publishedReleaseId":"%064x"`, revision, revision))
			if persistent {
				result = withFields(result, `"persistent":true`)
			}
			return result, nil
		}, Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil }}
	request := Request{Action: "desktop-image", Operation: "persist-publish"}
	if _, err := controller.Do(t.Context(), request); err == nil {
		t.Fatal("accepted failed publish")
	}
	status, err := controller.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || status.Mode != "keep" || !status.ImageUpdates.Persistent {
		t.Fatal("persistent contents hidden by policy", status, err)
	}
	reject = false
	result, err := controller.Do(t.Context(), request)
	if err != nil || result.Mode != "restore" || result.ImageUpdates.Persistent || result.ImageUpdates.PublishedRevision != 2 {
		t.Fatal(result, err)
	}
	if _, err := controller.Do(t.Context(), request); err == nil || revision != 2 {
		t.Fatal("repeated publish", err)
	}
}

func TestOldKeepDraftRequiresExplicitResolution(t *testing.T) {
	draft := false
	controller := FactoryController{Directory: t.TempDir(), SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			if verb != "baseline-status" && verb != "baseline-boot-status" {
				t.Fatal("modified old draft", verb)
			}
			return versionFixture(verb, "V0", "", draft), nil
		}, PersistVersionHandoff: func(string, []byte) error { t.Fatal("unexpected handoff"); return nil },
		Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil }}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-mode", Mode: "keep"}); err != nil {
		t.Fatal(err)
	}
	draft = true
	for _, req := range []Request{{Action: "desktop-start"}, {Action: "desktop-image", Operation: "persist-discard"}, {Action: "desktop-image", Operation: "publish"}} {
		if _, err := controller.Do(t.Context(), req); err == nil {
			t.Fatal("old draft was adopted", req)
		}
	}
	result, err := controller.Do(t.Context(), Request{Action: "desktop-mode", Mode: "restore", Snapshot: FactoryBaselineID})
	if err != nil || !result.ImageUpdates.Draft || result.Mode != "restore" {
		t.Fatal(result, err)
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
					if verb == "baseline-boot-status" {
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
	if !slices.Equal(calls, []string{"baseline-status", "baseline-boot-status", "baseline-status"}) {
		t.Fatalf("unexpected helper calls: %v", calls)
	}
}

func TestDesktopPublicationRequiresFreshPhysicalGeneration(t *testing.T) {
	receipt, err := decodeVersionReceipt(versionFixture("baseline-status", "V0", "V1", true, 9), "lab", "baseline-status")
	if err != nil {
		t.Fatal(err)
	}
	before := receipt.VersionResult
	for _, generation := range []uint64{8, 9, 11} {
		after, err := decodeVersionReceipt(versionFixture("baseline-publish", "V1", "V0", false, generation), "lab", "baseline-publish")
		if err != nil || matchesImageResult("baseline-publish", before, after.VersionResult) != (generation == 11) {
			t.Fatalf("generation %d: %v", generation, err)
		}
	}
	if matchesImageResult("baseline-publish", before, factorynative.VersionResult{Version: "V2", Previous: "V1"}) {
		t.Fatal("physical version leaked to desktop slots")
	}
}

func TestVersionReceiptRejectsUnexpectedMaintenanceState(t *testing.T) {
	for _, receipt := range []struct{ verb, data string }{
		{"baseline-status", string(withFields(versionFixture("baseline-status", "V0", "", true), `"persistent":true`))},
		{"baseline-persist", string(versionFixture("baseline-persist", "V0", "", false))},
		{"baseline-persist-resume", string(withFields(versionFixture("baseline-persist-resume", "V1", "V0", true), `"persistent":true`))},
		{"baseline-persist-discard", string(withFields(versionFixture("baseline-persist-discard", "V0", "", false), `"persistent":true`))},
		{"baseline-publish", string(versionFixture("baseline-publish", "V1", "V0", true))},
		{"baseline-discard", string(versionFixture("baseline-discard", "V1", "V0", true))},
		{"baseline-update", string(versionFixture("baseline-update", "V1", "V0", false))},
		{"baseline-status", strings.TrimSuffix(string(versionFixture("baseline-status", "V0", "", false)), "}") + `,"bootNext":""}`},
		{"baseline-rollback", strings.TrimSuffix(string(versionFixture("baseline-rollback", "V0", "", false)), "}") + `,"bootNext":"00AF"}`},
		{"baseline-repair", strings.Replace(string(versionFixture("baseline-repair", "V1", "V0", false)), `"bootNext":"00AF"`, `"bootNext":""`, 1)},
		{"baseline-repair", strings.Replace(string(versionFixture("baseline-repair", "V1", "V0", false)), "repair-handoff", "sealed-metadata", 1)},
		{"baseline-repair", strings.Replace(string(versionFixture("baseline-repair", "V1", "V0", false)), `"bootSlot":"V1"`, `"bootSlot":"V2"`, 1)},
		{"baseline-repair", strings.Replace(string(versionFixture("baseline-repair", "V0", "", false)), `"bootSlot":"V0"`, `"bootSlot":"V1"`, 1)},
		{"baseline-start", string(versionFixture("baseline-repair", "V1", "V0", false))},
	} {
		if _, err := decodeVersionReceipt([]byte(receipt.data), "lab", receipt.verb); err == nil {
			t.Fatalf("accepted inconsistent %s receipt: %s", receipt.verb, receipt.data)
		}
	}
}

var recoverableCacheFailure = "出厂桌面 helper baseline-start 未完成：exit status 1：factory-native requires offline maintenance: " + factorynative.ErrCacheRecoverable.Error() + ": WINCACHE $LogFile: unsupported NTFS journal 2.0"

func TestVersionedFactoryStartSchedulesRepairForRecoverableCache(t *testing.T) {
	var calls []string
	controller := FactoryController{
		SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			calls = append(calls, verb)
			switch verb {
			case "baseline-boot-status":
				return versionFixture(verb, "V1", "V0", true), nil
			case "baseline-start":
				return nil, errors.New(recoverableCacheFailure)
			case "baseline-repair":
				return versionFixture(verb, "V1", "V0", true), nil
			}
			t.Fatalf("unexpected helper verb %q", verb)
			return nil, nil
		},
		PersistVersionHandoff: func(verb string, entry []byte) error {
			calls = append(calls, "persist:"+verb)
			if !strings.Contains(string(entry), `"action":"baseline-repair"`) || !strings.Contains(string(entry), `"verification":"repair-handoff"`) ||
				!strings.Contains(string(entry), `"bootNext":"00AF"`) {
				t.Fatalf("invalid persisted repair receipt: %s", entry)
			}
			return nil
		},
		TakeRepairHandoff: func() (bool, error) { t.Fatal("handoff consumed during start"); return false, nil },
		Reboot:            func(context.Context) error { calls = append(calls, "reboot"); return nil },
	}
	reply, err := controller.Do(t.Context(), Request{Action: "desktop-start"})
	want := []string{"baseline-boot-status", "baseline-start", "baseline-repair", "persist:baseline-repair", "reboot"}
	if err != nil || !slices.Equal(calls, want) || reply.Ready || reply.Repair == nil || reply.Repair.Phase != "scheduled" || reply.Repair.Message == "" ||
		reply.Mode != "restore" || reply.Baseline != FactoryBaselineID || reply.FactoryBaseline == nil || reply.FactoryBaseline.Name != "V1" ||
		reply.ImageUpdates == nil || reply.ImageUpdates.Version != "V1" || reply.ImageUpdates.Previous != "V0" || !reply.ImageUpdates.Draft {
		t.Fatalf("reply=%+v, repair=%+v, err=%v, calls=%v", reply, reply.Repair, err, calls)
	}
}

func TestVersionedFactoryStartRepairFailsClosed(t *testing.T) {
	startErr := errors.New(recoverableCacheFailure)
	for name, test := range map[string]struct {
		repair  func() ([]byte, error)
		persist error
		reboot  error
	}{
		"helper error":    {repair: func() ([]byte, error) { return nil, errors.New("WINCACHE is clean; nothing to repair") }},
		"wrong action":    {repair: func() ([]byte, error) { return versionFixture("baseline-start", "V1", "V0", true), nil }},
		"wrong selection": {repair: func() ([]byte, error) { return versionFixture("baseline-repair", "V0", "V1", true), nil }},
		"draft changed":   {repair: func() ([]byte, error) { return versionFixture("baseline-repair", "V1", "V0", false), nil }},
		"bad bootNext": {repair: func() ([]byte, error) {
			return []byte(strings.Replace(string(versionFixture("baseline-repair", "V1", "V0", true)), "00AF", "AF", 1)), nil
		}},
		"persist failure": {repair: func() ([]byte, error) { return versionFixture("baseline-repair", "V1", "V0", true), nil }, persist: errors.New("fsync failed")},
		"reboot failure":  {repair: func() ([]byte, error) { return versionFixture("baseline-repair", "V1", "V0", true), nil }, reboot: errors.New("power denied")},
	} {
		t.Run(name, func(t *testing.T) {
			persisted := false
			controller := FactoryController{
				SystemID: "lab", Binding: "profile", Versioned: true,
				RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
					switch verb {
					case "baseline-boot-status":
						return versionFixture(verb, "V1", "V0", true), nil
					case "baseline-start":
						return nil, startErr
					}
					return test.repair()
				},
				PersistVersionHandoff: func(string, []byte) error {
					if test.persist == nil && test.reboot == nil {
						t.Fatal("persisted invalid repair receipt")
					}
					persisted = true
					return test.persist
				},
				Reboot: func(context.Context) error {
					if test.reboot == nil {
						t.Fatal("rebooted without durable repair receipt")
					}
					return test.reboot
				},
			}
			_, err := controller.Do(t.Context(), Request{Action: "desktop-start"})
			if err == nil || !errors.Is(err, startErr) || !strings.Contains(err.Error(), "自动修复未能安排") {
				t.Fatalf("unexpected result: %v", err)
			}
			if (test.persist != nil || test.reboot != nil) && !persisted {
				t.Fatal("expected handoff attempt")
			}
		})
	}
}

func TestVersionedFactoryStartDoesNotRepairUnrelatedFailures(t *testing.T) {
	startErr := errors.New("出厂桌面 helper baseline-start 未完成：exit status 1：ESP verification: unexpected boot entry")
	var calls []string
	controller := FactoryController{
		SystemID: "lab", Binding: "profile", Versioned: true,
		RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
			calls = append(calls, verb)
			if verb == "baseline-boot-status" {
				return versionFixture(verb, "V0", "", false), nil
			}
			return nil, startErr
		},
		PersistVersionHandoff: func(string, []byte) error { t.Fatal("persisted failed handoff"); return nil },
		Reboot:                func(context.Context) error { t.Fatal("rebooted after failed handoff"); return nil },
	}
	if _, err := controller.Do(t.Context(), Request{Action: "desktop-start"}); !errors.Is(err, startErr) || !slices.Equal(calls, []string{"baseline-boot-status", "baseline-start"}) {
		t.Fatalf("err=%v, calls=%v", err, calls)
	}
}

func TestVersionedFactoryStatusReportsRepairHandoff(t *testing.T) {
	statusErr := errors.New(recoverableCacheFailure)
	for name, test := range map[string]struct {
		taken     bool
		takeErr   error
		statusErr error
		phase     string
		ready     bool
	}{
		"completed":        {taken: true, phase: "completed", ready: true},
		"failed":           {taken: true, statusErr: statusErr, phase: "failed"},
		"no handoff":       {ready: true},
		"no handoff error": {statusErr: statusErr},
		"take error":       {takeErr: errors.New("permission denied"), ready: true},
	} {
		t.Run(name, func(t *testing.T) {
			var calls []string
			controller := FactoryController{
				SystemID: "lab", Binding: "profile", Versioned: true,
				RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
					calls = append(calls, verb)
					if test.statusErr != nil {
						return nil, test.statusErr
					}
					return versionFixture(verb, "V1", "V0", false), nil
				},
				TakeRepairHandoff:     func() (bool, error) { calls = append(calls, "take"); return test.taken, test.takeErr },
				PersistVersionHandoff: func(string, []byte) error { t.Fatal("status persisted a handoff"); return nil },
				Reboot:                func(context.Context) error { t.Fatal("status rebooted"); return nil },
			}
			reply, err := controller.Do(t.Context(), Request{Action: "desktop-status"})
			if err != nil || reply.Ready != test.ready || !slices.Equal(calls, []string{"take", "baseline-status"}) {
				t.Fatalf("reply=%+v, err=%v, calls=%v", reply, err, calls)
			}
			if test.phase == "" {
				if reply.Repair != nil {
					t.Fatalf("unexpected repair state: %+v", reply.Repair)
				}
			} else if reply.Repair == nil || reply.Repair.Phase != test.phase || reply.Repair.Message == "" {
				t.Fatalf("unexpected repair state: %+v", reply.Repair)
			}
			if test.statusErr != nil && !strings.Contains(reply.Reason, test.statusErr.Error()) {
				t.Fatalf("status reason lost: %q", reply.Reason)
			}
			if test.takeErr != nil && !strings.Contains(reply.Reason, test.takeErr.Error()) {
				t.Fatalf("handoff error not reported: %q", reply.Reason)
			}
			if test.ready && test.takeErr == nil && reply.Reason != "" {
				t.Fatalf("unexpected reason: %q", reply.Reason)
			}
		})
	}
}

package baseline

import (
	"errors"
	"reflect"
	"testing"
)

func legacyCatalog(engine *Engine, versions ...Version) Catalog {
	base := Version{Image: artifact("base"), Template: artifact("blank-0")}
	return Catalog{Format: legacyFormat, Binding: engine.binding, Revision: 4, Versions: append([]Version{base}, versions...)}
}

func TestSimpleMigrationReusesVerifiedV1AndPreservesActive(t *testing.T) {
	engine, _ := testEngine(t)
	version := Version{ID: 1, Image: artifact("old-image"), Template: artifact("old-template")}
	legacy := legacyCatalog(engine, version)
	legacy.Latest = 1
	legacy.Active = &WorkingLayer{Role: NormalRole, Parent: 1, FileID: "legacy-active"}
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Plan(Normal); !errors.Is(err, ErrMigrationRequired) {
		t.Fatalf("old catalog could boot without migration: %v", err)
	}
	plan, err := engine.PlanSimpleMigration()
	if err != nil || !plan.Reuse || plan.Version != 1 || plan.Default != V1 {
		t.Fatalf("unexpected migration preview: %+v %v", plan, err)
	}
	tx, err := engine.PrepareSimpleMigration()
	if err != nil || tx.Plan != plan {
		t.Fatalf("unexpected migration intent: %+v %v", tx, err)
	}
	if err := engine.Commit(tx, Evidence{ActiveFileID: "legacy-active"}); !errors.Is(err, ErrPending) {
		t.Fatalf("migration accepted absent V1 readback: %v", err)
	}
	evidence := Evidence{ActiveFileID: "legacy-active", Image: version.Image, Template: version.Template}
	if err := engine.Commit(tx, evidence); err != nil {
		t.Fatal(err)
	}
	migrated := load(t, engine)
	if selected, ok := migrated.SlotVersion(V1); !ok || selected != version || migrated.LatestSlot() != V1 || !reflect.DeepEqual(migrated.Active, legacy.Active) {
		t.Fatalf("migration changed registered state: %+v", migrated)
	}
	rollback, err := engine.PrepareMigrationRollback()
	if err != nil || !rollback.Plan.Reuse {
		t.Fatalf("reused V1 must not be moved during rollback: %+v %v", rollback, err)
	}
	if err := engine.Commit(rollback, evidence); err != nil {
		t.Fatal(err)
	}
	legacy.Revision += 2
	if after := load(t, engine); !reflect.DeepEqual(after, legacy) {
		t.Fatalf("rollback did not restore exact legacy roles and history: %+v", after)
	}
}

func TestLegacyMigrationRequiresExplicitBranchAndBlocksDraftOrPending(t *testing.T) {
	engine, _ := testEngine(t)
	legacy := legacyCatalog(engine,
		Version{ID: 1, Image: artifact("old-1"), Template: artifact("old-blank-1")},
		Version{ID: 2, Parent: 1, Image: artifact("old-2"), Template: artifact("old-blank-2")},
		Version{ID: 3, Image: artifact("old-3"), Template: artifact("old-blank-3")})
	legacy.Latest = 1
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PrepareSimpleMigration(); err == nil {
		t.Fatal("branched history was automatically migrated")
	}
	if _, err := engine.PlanMigration(MigrationRequest{Default: V0}); err == nil {
		t.Fatal("branch omitted without rejection")
	}
	request := MigrationRequest{Source: 2, Default: V0}
	draft := Draft{ID: "00112233445566778899aabbccddeeff", Parent: 1, FileID: "draft"}
	legacy.Draft = &draft
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PrepareMigration(request); err == nil || !reflect.DeepEqual(load(t, engine).Draft, &draft) {
		t.Fatal("legacy draft was not preserved and blocked")
	}
	legacy.Draft = nil
	legacy.Pending = &Transaction{ID: draft.ID, Revision: legacy.Revision, Plan: Plan{Action: Normal, Parent: 1}}
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PrepareMigration(request); !errors.Is(err, ErrPending) {
		t.Fatalf("legacy pending state was not preserved: %v", err)
	}
	legacy.Pending = nil
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	tx, err := engine.PrepareMigration(request)
	if err != nil || tx.Plan.Version != 4 || tx.Plan.Source != 2 || tx.Plan.Parent != 0 || tx.Plan.Reuse {
		t.Fatalf("unconfirmed branch or wrong output generation: %+v %v", tx, err)
	}
	if err := engine.Commit(tx, Evidence{Image: artifact("new"), Template: artifact("new-blank")}); err != nil {
		t.Fatal(err)
	}
	if after := load(t, engine); after.Published != 4 || after.LatestSlot() != V0 || len(after.Versions) != 2 || !reflect.DeepEqual(after.LegacyBackup.Catalog, legacy) {
		t.Fatalf("migration lost prior selection or backup: %+v", after)
	}
}

func TestImportLeavesActiveAndItsDetachedParentUntouched(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft", RetiredFileID: "draft", Image: artifact("release-one"), Template: artifact("blank-one")})
	apply(t, engine, Normal, Evidence{ActiveFileID: "normal"})
	baseDigest := artifact("base").ContentDigest
	if _, err := engine.PlanImport(ImportRequest{BaseDigest: baseDigest, Default: V0}); err == nil {
		t.Fatal("V0-only import silently removed V1")
	}
	image := artifact("imported-image")
	image.ContentDigest = [32]byte{7}
	if _, err := engine.PlanImport(ImportRequest{BaseDigest: [32]byte{8}, ImageDigest: image.ContentDigest, Default: V1}); err == nil {
		t.Fatal("mismatched factory image was accepted")
	}
	request := ImportRequest{BaseDigest: baseDigest, ImageDigest: image.ContentDigest, Default: V0}
	tx, err := engine.PrepareImport(request)
	if err != nil || tx.Plan.Version != 2 || tx.Plan.Parent != 0 {
		t.Fatalf("cannot stage portable V1: %+v %v", tx, err)
	}
	template := artifact("imported-blank")
	if err := engine.Commit(tx, Evidence{ActiveFileID: "normal", Image: artifact("wrong-content"), Template: template}); !errors.Is(err, ErrPending) {
		t.Fatalf("wrong package digest was accepted: %v", err)
	}
	if err := engine.Commit(tx, Evidence{ActiveFileID: "normal", Image: image, Template: template}); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if old, ok := after.Lookup(1); !ok || old.Image.FileID != "release-one" || after.Active.Parent != 1 ||
		after.LatestSlot() != V0 || after.Published != 2 || len(after.ReclaimableVersions()) != 0 {
		t.Fatalf("import lost the old active parent's identity or default slot: %+v", after)
	}
	drop, err := engine.PrepareImport(ImportRequest{BaseDigest: baseDigest, Default: V0, AllowDropV1: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Commit(drop, Evidence{ActiveFileID: "normal"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := load(t, engine).SlotVersion(V1); ok {
		t.Fatal("V0-only import left V1 selectable")
	}
}

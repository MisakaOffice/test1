package baseline

import (
	"errors"
	"os"
	"testing"
)

func compactEvidence(fileID string, digest [32]byte) Evidence {
	image := artifact(fileID)
	image.ContentDigest = digest
	return Evidence{Image: image, RetiredFileID: "base"}
}

func TestCompactMigratedBaseTracksLegacyBootEvidence(t *testing.T) {
	engine, _ := testEngine(t)
	legacy := legacyCatalog(engine)
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	migration, err := engine.PrepareSimpleMigration()
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Commit(migration, Evidence{}); err != nil {
		t.Fatal(err)
	}
	original := legacy.Versions[0].Image
	next := compactEvidence("compact-base", [32]byte{91})
	tx, err := engine.PrepareCompactBase(original.ContentDigest, next.Image.ContentDigest)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Commit(tx, next); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if after.LegacyBackup.Catalog.Versions[0] != after.Versions[0] || after.PreviousBase.Image != original {
		t.Fatal("migrated evidence did not follow V0")
	}
}

func TestCompactBaseReplacesFileButKeepsLineage(t *testing.T) {
	engine, _ := testEngine(t)
	engine.systemID = testReleaseSystem
	stageRelease(t, engine, 1)
	before := load(t, engine)
	oldDigest := before.Versions[0].Image.ContentDigest
	newDigest := [32]byte{7, 7}
	for _, bad := range [][2][32]byte{{{9}, newDigest}, {oldDigest, oldDigest}, {oldDigest, {}}} {
		if _, err := engine.PlanCompactBase(bad[0], bad[1]); err == nil {
			t.Fatalf("accepted compaction plan %x -> %x", bad[0][:2], bad[1][:2])
		}
	}
	tx, err := engine.PrepareCompactBase(oldDigest, newDigest)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Plan.Action != CompactBase || tx.Plan.BaseDigest != oldDigest || tx.Plan.ImageDigest != newDigest {
		t.Fatalf("wrong compaction plan: %+v", tx.Plan)
	}
	if _, err := engine.Prepare(Normal); !errors.Is(err, ErrPending) {
		t.Fatalf("pending compaction did not block boots: %v", err)
	}
	if err := engine.Commit(tx, compactEvidence("base", newDigest)); !errors.Is(err, ErrPending) {
		t.Fatalf("accepted a reused file identity: %v", err)
	}
	if err := engine.Commit(tx, compactEvidence("compact-base", oldDigest)); !errors.Is(err, ErrPending) {
		t.Fatalf("accepted the wrong digest: %v", err)
	}
	if err := engine.Commit(tx, Evidence{Image: compactEvidence("compact-base", newDigest).Image, RetiredFileID: "other"}); !errors.Is(err, ErrPending) {
		t.Fatalf("accepted wrong retired identity: %v", err)
	}
	if err := engine.Commit(tx, compactEvidence("compact-base", newDigest)); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if after.Versions[0].Image.FileID != "compact-base" || after.Versions[0].Image.ContentDigest != newDigest || after.Lineage() != oldDigest || after.BaseLineage != oldDigest {
		t.Fatalf("compaction changed lineage or did not install the new file: %+v", after.Versions[0])
	}
	if after.PreviousBase == nil || after.PreviousBase.TxID != tx.ID || after.PreviousBase.Image != before.Versions[0].Image || after.PreviousBase.Name() != tx.RetiredName() {
		t.Fatalf("previous base not retained: %+v", after.PreviousBase)
	}
	retired := after.ReclaimableOrdinary()
	if len(retired) != 1 || retired[0] != (RetiredOrdinary{TxID: tx.ID, FileID: "base"}) || retired[0].Name() != tx.RetiredName() {
		t.Fatalf("old base not queued for reclaim: %+v", retired)
	}
	if !before.ReleaseHistory().Equal(after.ReleaseHistory()) || after.Revision != before.Revision+1 {
		t.Fatal("compaction altered release history or revision stepping")
	}
	if _, err := engine.PrepareCompactBase(newDigest, [32]byte{8}); err == nil {
		t.Fatal("allowed a second compaction while the previous base is retained")
	}
	stageRelease(t, engine, 2)
	if head, _ := load(t, engine).ReleaseHistory().Latest(); head.V0Digest != hexDigest(oldDigest) {
		t.Fatalf("publish after compaction switched V0 lineage: %s", head.V0Digest)
	}
	if err := engine.ConfirmOrdinaryReclaimed(load(t, engine).Revision, retired[0]); err != nil {
		t.Fatal(err)
	}
	final := load(t, engine)
	if final.PreviousBase != nil || len(final.OldOrdinary) != 0 || final.Lineage() != oldDigest {
		t.Fatalf("reclaim did not release the previous base: %+v", final)
	}
	if _, err := engine.PlanCompactBaseRollback(); err == nil {
		t.Fatal("rollback offered after the old base was reclaimed")
	}
}

func TestCompactBaseRollbackRestoresPreviousFile(t *testing.T) {
	engine, _ := testEngine(t)
	engine.systemID = testReleaseSystem
	stageRelease(t, engine, 1)
	original := load(t, engine).Versions[0].Image
	newDigest := [32]byte{7, 7}
	if _, err := engine.PrepareCompactBaseRollback(); err == nil {
		t.Fatal("rollback offered without a previous base")
	}
	tx, err := engine.PrepareCompactBase(original.ContentDigest, newDigest)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Commit(tx, compactEvidence("compact-base", newDigest)); err != nil {
		t.Fatal(err)
	}
	rollback, err := engine.PrepareCompactBaseRollback()
	if err != nil {
		t.Fatal(err)
	}
	if rollback.Plan.Action != RollbackCompactBase || rollback.Plan.BaseDigest != newDigest || rollback.Plan.ImageDigest != original.ContentDigest {
		t.Fatalf("wrong rollback plan: %+v", rollback.Plan)
	}
	if err := engine.Commit(rollback, Evidence{RetiredFileID: "base"}); !errors.Is(err, ErrPending) {
		t.Fatalf("rollback accepted wrong retired identity: %v", err)
	}
	restored := original
	restored.QuickDigest = [32]byte{19}
	if err := engine.Commit(rollback, Evidence{RetiredFileID: "compact-base"}); !errors.Is(err, ErrPending) {
		t.Fatalf("rollback accepted missing restored evidence: %v", err)
	}
	if err := engine.Commit(rollback, Evidence{Image: restored, RetiredFileID: "compact-base"}); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if after.Versions[0].Image != restored || after.PreviousBase != nil || len(after.OldOrdinary) != 0 || after.Lineage() != original.ContentDigest || after.BaseLineage != original.ContentDigest {
		t.Fatalf("rollback did not restore the original base: %+v", after)
	}
	if _, err := engine.PrepareCompactBase(original.ContentDigest, newDigest); err != nil {
		t.Fatalf("compaction unavailable after rollback: %v", err)
	}
}

func TestAbortCompactBaseOnlyClearsMatchingIntent(t *testing.T) {
	engine, _ := testEngine(t)
	base := load(t, engine).Versions[0].Image
	normal := prepare(t, engine, Normal)
	if err := engine.AbortCompactBase(normal); !errors.Is(err, ErrStale) {
		t.Fatalf("aborted a non-compaction transaction: %v", err)
	}
	if err := engine.Commit(normal, Evidence{ActiveFileID: "booted", RetiredFileID: "legacy"}); err != nil {
		t.Fatal(err)
	}
	tx, err := engine.PrepareCompactBase(base.ContentDigest, [32]byte{7})
	if err != nil {
		t.Fatal(err)
	}
	other := tx
	other.ID = "00000000000000000000000000000000"
	if err := engine.AbortCompactBase(other); !errors.Is(err, ErrStale) {
		t.Fatalf("aborted a different transaction: %v", err)
	}
	before := load(t, engine)
	if err := engine.AbortCompactBase(tx); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if after.Pending != nil || after.Revision != before.Revision+1 || after.Versions[0].Image != base || after.PreviousBase != nil {
		t.Fatalf("abort changed more than the intent: %+v", after)
	}
	if err := engine.AbortCompactBase(tx); !errors.Is(err, ErrStale) {
		t.Fatalf("second abort accepted: %v", err)
	}
}

func TestRebindKeepsRevisionAndRequiresNewBinding(t *testing.T) {
	engine, store := testEngine(t)
	base := load(t, engine).Versions[0].Image
	tx, err := engine.PrepareCompactBase(base.ContentDigest, [32]byte{7})
	if err != nil {
		t.Fatal(err)
	}
	before := load(t, engine)
	next := Binding{Installation: before.Binding.Installation, SealGeneration: "seal-2"}
	if err := engine.Rebind(Binding{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted empty binding: %v", err)
	}
	if err := engine.Rebind(next); err != nil {
		t.Fatal(err)
	}
	stale := &Engine{store: store, binding: before.Binding, key: engine.key}
	if _, err := stale.Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("old binding still opens catalog: %v", err)
	}
	rebound := &Engine{store: store, binding: next, key: engine.key}
	after := load(t, rebound)
	if after.Binding != next || after.Revision != before.Revision || after.Pending == nil || *after.Pending != tx {
		t.Fatalf("rebind changed revision or lost intent: %+v", after)
	}
	if err := rebound.Commit(tx, compactEvidence("compact-base", [32]byte{7})); err != nil {
		t.Fatal(err)
	}
}

func TestPeekPendingActionReadsUnauthenticatedIntent(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if action, ok := PeekPendingAction(root); ok || action != "" {
		t.Fatalf("peek reported %q without a catalog", action)
	}
	engine, store := testEngine(t)
	write := func() {
		if err := os.WriteFile(dir+"/"+CatalogName, store.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if action, ok := PeekPendingAction(root); ok || action != "" {
		t.Fatalf("peek reported %q without a pending transaction", action)
	}
	base := load(t, engine).Versions[0].Image
	if _, err := engine.PrepareCompactBase(base.ContentDigest, [32]byte{7}); err != nil {
		t.Fatal(err)
	}
	write()
	if action, ok := PeekPendingAction(root); !ok || action != CompactBase {
		t.Fatalf("peek = %q, %v", action, ok)
	}
	if err := os.WriteFile(dir+"/"+CatalogName, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if action, ok := PeekPendingAction(root); ok || action != "" {
		t.Fatalf("peek reported %q for a corrupt file", action)
	}
}

func TestInitializeWithLineageRecordsDistinctLineage(t *testing.T) {
	store := &memoryStore{}
	engine := &Engine{store: store, binding: Binding{"installation", "seal"}, key: [32]byte{1}, systemID: testReleaseSystem}
	lineage := [32]byte{5, 5}
	if err := engine.InitializeWithLineage(artifact("base"), artifact("blank-0"), "legacy", lineage); err != nil {
		t.Fatal(err)
	}
	catalog := load(t, engine)
	if catalog.Lineage() != lineage || catalog.BaseLineage != lineage || catalog.Versions[0].Image.ContentDigest == lineage {
		t.Fatalf("lineage not recorded: %+v", catalog)
	}
	same := &Engine{store: &memoryStore{}, binding: engine.binding, key: engine.key}
	if err := same.InitializeWithLineage(artifact("base"), artifact("blank-0"), "", artifact("base").ContentDigest); err != nil {
		t.Fatal(err)
	}
	if load(t, same).BaseLineage != ([32]byte{}) {
		t.Fatal("lineage equal to the file digest should stay implicit")
	}
}

package baseline

import (
	"errors"
	"testing"
)

func TestPersistentSessionIsNotAnUpdate(t *testing.T) {
	engine, _ := testEngine(t)
	engine.systemID = "lab"
	apply(t, engine, StartPersistent, Evidence{ActiveFileID: "work", RetiredFileID: "legacy"})
	for range 2 {
		apply(t, engine, ResumePersistent, Evidence{ActiveFileID: "work"})
	}
	before := load(t, engine)
	if !before.Persistent() || before.Draft != nil || before.Active.FileID != "work" || before.BootSequence != 3 {
		t.Fatal(before)
	}
	for _, action := range []Action{Normal, StartUpdate, StartPersistent, Resume, Publish, Discard, RollbackPrevious} {
		if _, err := engine.Prepare(action); err == nil {
			t.Fatal("unresolved layer allowed", action)
		}
	}
	if _, err := engine.PlanImport(ImportRequest{BaseDigest: before.Lineage(), Default: V0}); err == nil {
		t.Fatal("import bypassed work layer")
	}
	tx := prepare(t, engine, PublishPersistent)
	if err := engine.Abort(tx, func(Catalog, Transaction) error { return nil }); err != nil || !load(t, engine).Persistent() {
		t.Fatal("interrupted publish lost layer", err)
	}
	tx = prepare(t, engine, PublishPersistent)
	evidence := Evidence{RetiredFileID: "work", Image: artifact("version"), Template: artifact("template")}
	if err := engine.Commit(tx, evidence); err != nil {
		t.Fatal(err)
	}
	if err := engine.Commit(tx, evidence); !errors.Is(err, ErrStale) {
		t.Fatal("replayed publication", err)
	}
	after := load(t, engine)
	head, ok := after.ReleaseHistory().Latest()
	if !ok || head.Revision != 1 || after.Draft != nil || after.Active != nil || after.Versions[0] != before.Versions[0] || after.LatestSlot() != V1 {
		t.Fatal(after)
	}
	apply(t, engine, RollbackPrevious, Evidence{})
	apply(t, engine, StartPersistent, Evidence{ActiveFileID: "branch"})
	if load(t, engine).Active.Parent != 0 {
		t.Fatal("did not start from selected V0")
	}
	if _, err := engine.Prepare(PublishPersistent); err == nil {
		t.Fatal("allowed V0 branch to overwrite V1")
	}
	apply(t, engine, DiscardPersistent, Evidence{RetiredFileID: "branch"})
	end := load(t, engine)
	if end.LatestSlot() != V0 || end.Active != nil || end.Draft != nil || end.Published != after.Published {
		t.Fatal(end)
	}
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft"})
	for _, action := range []Action{StartPersistent, ResumePersistent, PublishPersistent, DiscardPersistent} {
		if _, err := engine.Prepare(action); err == nil {
			t.Fatal("adopted an existing draft", action)
		}
	}
}

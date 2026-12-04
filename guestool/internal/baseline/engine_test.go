package baseline

import (
	"errors"
	"io/fs"
	"reflect"
	"testing"
)

func TestDraftSurvivesNormalBootAndPublishesAfterResume(t *testing.T) {
	engine, store := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-file", RetiredFileID: "legacy"})
	before := load(t, engine)
	if before.Active.Role != DraftRole || before.Draft.Parent != 0 || before.Draft.Name() == ActiveName {
		t.Fatalf("unexpected draft: %+v", before)
	}
	apply(t, engine, Normal, Evidence{ActiveFileID: "normal-file", ParkedDraftFileID: "draft-file"})
	parked := load(t, engine)
	if parked.Active.Role != NormalRole || !reflect.DeepEqual(before.Draft, parked.Draft) || parked.Latest != 0 {
		t.Fatalf("normal start lost or published the draft: %+v", parked)
	}
	apply(t, engine, Resume, Evidence{ActiveFileID: "draft-file", RetiredFileID: "normal-file"})
	image, template := artifact("published-image"), artifact("blank-1")
	tx := prepare(t, engine, Publish)
	if tx.Plan.Version != 1 || tx.Plan.Parent != 0 || tx.Plan.Version.ImageName() != "version-1.vhdx" {
		t.Fatalf("wrong publish plan: %+v", tx)
	}
	if err := engine.Commit(tx, Evidence{DraftFileID: "draft-file", RetiredFileID: "draft-file", Image: image, Template: template}); err != nil {
		t.Fatal(err)
	}
	reopened := &Engine{store: store, binding: engine.binding, key: engine.key}
	after := load(t, reopened)
	if after.Latest != 1 || after.Active != nil || after.Draft != nil || after.Pending != nil ||
		after.Versions[1] != (Version{ID: 1, Parent: 0, Image: image, Template: template}) ||
		after.Versions[0].ID.ImageName() != "base.vhdx" || after.Versions[0].ID.TemplateName() != "blank.vhdx" {
		t.Fatalf("unexpected published catalog: %+v", after)
	}
	if err := reopened.Commit(tx, Evidence{Image: image, Template: template}); !errors.Is(err, ErrStale) {
		t.Fatalf("duplicate commit was not rejected: %v", err)
	}
}

func TestRollbackKeepsHistoryAndNeverReusesVersionNumbers(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-1", RetiredFileID: "legacy"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft-1", RetiredFileID: "draft-1", Image: artifact("published-1"), Template: artifact("blank-1")})
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-2"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft-2", RetiredFileID: "draft-2", Image: artifact("published-2"), Template: artifact("blank-2")})
	apply(t, engine, RollbackPrevious, Evidence{})
	after := load(t, engine)
	if detached, ok := after.Lookup(1); after.Latest != 0 || len(after.Versions) != 2 || after.Published != 2 || !ok || detached.Parent != 0 {
		t.Fatalf("rollback removed history or selected wrong parent: %+v", after)
	}
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-3"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft-3", RetiredFileID: "draft-3", Image: artifact("published-3"), Template: artifact("blank-3")})
	after = load(t, engine)
	if detached, ok := after.Lookup(2); after.Latest != 3 || after.Versions[1].Parent != 0 || !ok || detached.Image.FileID != "published-2" {
		t.Fatalf("publish after rollback overwrote history: %+v", after)
	}
}

func TestDiscardParkedDraftLeavesOrdinaryActiveAlone(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-file", RetiredFileID: "legacy"})
	apply(t, engine, Normal, Evidence{ActiveFileID: "normal-file", ParkedDraftFileID: "draft-file"})
	apply(t, engine, Discard, Evidence{ActiveFileID: "normal-file", RetiredFileID: "draft-file"})
	after := load(t, engine)
	if after.Latest != 0 || after.Draft != nil || after.Active.Role != NormalRole || after.Active.FileID != "normal-file" {
		t.Fatalf("discard changed ordinary session: %+v", after)
	}
	if _, err := engine.Prepare(Publish); err == nil {
		t.Fatal("allowed publishing an ordinary session")
	}
}

func TestPublishParkedDraftRequiresPreservingOrdinaryActive(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-file", RetiredFileID: "legacy"})
	apply(t, engine, Normal, Evidence{ActiveFileID: "ordinary", ParkedDraftFileID: "draft-file"})
	tx := prepare(t, engine, Publish)
	wrong := Evidence{DraftFileID: "draft-file", ActiveFileID: "ordinary", Image: artifact("ordinary"), Template: artifact("blank-1")}
	if err := engine.Commit(tx, wrong); !errors.Is(err, ErrPending) {
		t.Fatalf("ordinary active layer was accepted for publish: %v", err)
	}
	alias := Evidence{DraftFileID: "draft-file", ActiveFileID: "ordinary", Image: artifact("published"), Template: artifact("blank-0")}
	if err := engine.Commit(tx, alias); !errors.Is(err, ErrPending) {
		t.Fatalf("aliased template did not leave a recoverable intent: %v", err)
	}
	if catalog := load(t, engine); catalog.DraftPath() != catalog.Draft.Name() || catalog.Pending == nil || catalog.Latest != 0 {
		t.Fatalf("wrong evidence changed committed state: %+v", catalog)
	}
	evidence := Evidence{DraftFileID: "draft-file", ActiveFileID: "ordinary", Image: artifact("published"), Template: artifact("blank-1")}
	if err := engine.Commit(tx, evidence); err != nil {
		t.Fatal(err)
	}
	if catalog := load(t, engine); catalog.Active.Role != NormalRole || catalog.Active.Parent != 0 || catalog.Latest != 1 {
		t.Fatalf("publishing the parked draft touched ordinary work: %+v", catalog)
	}
}

func TestRollbackPreservesDraftAndItCanStillPublish(t *testing.T) {
	engine, _ := testEngine(t)
	if _, err := engine.Plan(RollbackPrevious); err == nil {
		t.Fatal("V0 unexpectedly had a previous version")
	}
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-1", RetiredFileID: "legacy"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft-1", RetiredFileID: "draft-1", Image: artifact("published-1"), Template: artifact("blank-1")})
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-2"})
	before := load(t, engine)
	apply(t, engine, RollbackPrevious, Evidence{})
	after := load(t, engine)
	if after.Latest != 0 || !reflect.DeepEqual(before.Draft, after.Draft) || after.DraftPath() != ActiveName {
		t.Fatalf("rollback did not preserve draft: %+v", after)
	}
	if plan, err := engine.Plan(Publish); err != nil || plan.Source != 1 || plan.Parent != 0 {
		t.Fatalf("ordinary boot selection invalidated the registered draft: %+v %v", plan, err)
	}
	apply(t, engine, Resume, Evidence{ActiveFileID: "draft-2"})
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft-2"})
	if after := load(t, engine); after.Active != nil || after.Draft != nil || after.Latest != 0 {
		t.Fatalf("discard of the active draft did not clean up its role: %+v", after)
	}
}

func TestPendingIntentBlocksNewWorkAndRejectsWrongEvidence(t *testing.T) {
	engine, store := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-file", RetiredFileID: "legacy"})
	tx := prepare(t, engine, Normal)
	reopened := &Engine{store: store, binding: engine.binding, key: engine.key}
	if _, err := reopened.Prepare(Normal); !errors.Is(err, ErrPending) {
		t.Fatalf("duplicate prepare: %v", err)
	}
	if err := reopened.Commit(tx, Evidence{ActiveFileID: "normal-file", ParkedDraftFileID: "impostor"}); err == nil {
		t.Fatal("accepted replacement draft")
	}
	wrong := tx
	wrong.Plan.Action = Publish
	if err := reopened.Commit(wrong, Evidence{}); !errors.Is(err, ErrStale) {
		t.Fatalf("accepted changed pending plan: %v", err)
	}
	pending := load(t, reopened)
	if pending.Latest != 0 || pending.Active.Role != DraftRole || pending.Pending == nil || *pending.Pending != tx {
		t.Fatalf("lost original state or intent: %+v", pending)
	}
	if err := reopened.Commit(*pending.Pending, Evidence{ActiveFileID: "normal-file", ParkedDraftFileID: "draft-file"}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticationBindsCatalogToBothInstallationAndSeal(t *testing.T) {
	engine, store := testEngine(t)
	prepare(t, engine, Normal)
	for _, variant := range []struct {
		binding Binding
		key     [32]byte
	}{
		{Binding{"another-installation", engine.binding.SealGeneration}, engine.key},
		{Binding{engine.binding.Installation, "another-seal"}, engine.key},
		{engine.binding, [32]byte{90}},
	} {
		wrong := &Engine{store: store, binding: variant.binding, key: variant.key}
		if catalog, err := wrong.Load(); !errors.Is(err, ErrInvalid) || catalog.Pending != nil {
			t.Fatalf("accepted unbound catalog: %+v, %v", catalog, err)
		}
	}
	store.data[len(store.data)/2] ^= 1
	if _, err := engine.Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted corrupted intent: %v", err)
	}
	if err := engine.Initialize(artifact("base"), artifact("blank-0"), "legacy"); err == nil {
		t.Fatal("overwrote corruption with a fresh V0 catalog")
	}
}

type memoryStore struct{ data []byte }

func (store *memoryStore) read() ([]byte, error) {
	if store.data == nil {
		return nil, fs.ErrNotExist
	}
	return append([]byte(nil), store.data...), nil
}

func (store *memoryStore) write(data []byte) error {
	store.data = append([]byte(nil), data...)
	return nil
}

func artifact(id string) Artifact {
	return Artifact{FileID: id, QuickDigest: [32]byte{1}, ContentDigest: [32]byte{2}}
}

func testEngine(t *testing.T) (*Engine, *memoryStore) {
	t.Helper()
	store := &memoryStore{}
	engine := &Engine{store: store, binding: Binding{"installation", "seal"}, key: [32]byte{1}}
	if err := engine.Initialize(artifact("base"), artifact("blank-0"), "legacy"); err != nil {
		t.Fatal(err)
	}
	return engine, store
}

func load(t *testing.T, engine *Engine) Catalog {
	t.Helper()
	catalog, err := engine.Load()
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func prepare(t *testing.T, engine *Engine, action Action) Transaction {
	t.Helper()
	tx, err := engine.Prepare(action)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func apply(t *testing.T, engine *Engine, action Action, evidence Evidence) {
	t.Helper()
	if err := engine.Commit(prepare(t, engine, action), evidence); err != nil {
		t.Fatalf("commit %s: %v", action, err)
	}
}

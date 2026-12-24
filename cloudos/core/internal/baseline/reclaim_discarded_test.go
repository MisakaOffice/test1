package baseline

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestDiscardedDraftNotReclaimableUntilNextBoot(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft"})
	catalog := load(t, engine)
	if catalog.BootSequence != 1 || len(catalog.RetiredDrafts) != 1 || catalog.RetiredDrafts[0].DiscardedAtBoot != 1 {
		t.Fatalf("discard did not record the boot sequence: %+v", catalog)
	}
	if candidates := catalog.ReclaimableDiscardedDrafts(); len(candidates) != 0 {
		t.Fatalf("discarded draft reclaimable before a later boot: %+v", candidates)
	}
	if err := engine.ConfirmDiscardedDraftReclaimed(catalog.Revision, catalog.RetiredDrafts[0]); !errors.Is(err, ErrStale) {
		t.Fatalf("confirm accepted an ineligible discarded draft: %v", err)
	}
	if len(load(t, engine).RetiredDrafts) != 1 {
		t.Fatal("refused confirmation changed the catalog")
	}
}

func TestDiscardedDraftReclaimableAfterNormalBoot(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft"})
	apply(t, engine, Normal, Evidence{ActiveFileID: "working"})
	catalog := load(t, engine)
	candidates := catalog.ReclaimableDiscardedDrafts()
	if catalog.BootSequence != 2 || len(candidates) != 1 || candidates[0].Draft.FileID != "draft" || candidates[0].PublishedAs != 0 {
		t.Fatalf("discarded draft not reclaimable after a boot: %+v %+v", catalog, candidates)
	}
	if published := catalog.ReclaimablePublishedDrafts(); len(published) != 0 {
		t.Fatalf("discarded draft offered as published: %+v", published)
	}
	if err := engine.ConfirmDiscardedDraftReclaimed(catalog.Revision, candidates[0]); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if after.Revision != catalog.Revision+1 || len(after.RetiredDrafts) != 0 || len(after.ReclaimableDiscardedDrafts()) != 0 {
		t.Fatalf("confirmation did not forget the discarded draft: %+v", after)
	}
}

func TestDiscardedDraftNotReclaimableWhileLiveDraftExists(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-1", RetiredFileID: "legacy"})
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft-1"})
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-2"})
	catalog := load(t, engine)
	if catalog.Draft == nil || catalog.BootSequence != 2 {
		t.Fatalf("unexpected catalog: %+v", catalog)
	}
	if candidates := catalog.ReclaimableDiscardedDrafts(); len(candidates) != 0 {
		t.Fatalf("discarded draft reclaimable while a live draft exists: %+v", candidates)
	}
	if err := engine.ConfirmDiscardedDraftReclaimed(catalog.Revision, catalog.RetiredDrafts[0]); !errors.Is(err, ErrStale) {
		t.Fatalf("confirm accepted a discarded draft while a live draft exists: %v", err)
	}
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft-2"})
	if candidates := load(t, engine).ReclaimableDiscardedDrafts(); len(candidates) != 1 || candidates[0].Draft.FileID != "draft-1" {
		t.Fatalf("expected only the older discarded draft: %+v", candidates)
	}
	apply(t, engine, Normal, Evidence{ActiveFileID: "working"})
	if candidates := load(t, engine).ReclaimableDiscardedDrafts(); len(candidates) != 2 {
		t.Fatalf("expected both discarded drafts after a boot: %+v", candidates)
	}
}

func TestConfirmDiscardedDraftRejectsStaleRevision(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft"})
	apply(t, engine, Normal, Evidence{ActiveFileID: "working"})
	catalog := load(t, engine)
	candidate := catalog.ReclaimableDiscardedDrafts()[0]
	if err := engine.ConfirmDiscardedDraftReclaimed(catalog.Revision-1, candidate); !errors.Is(err, ErrStale) {
		t.Fatalf("stale revision accepted: %v", err)
	}
	wrong := candidate
	wrong.Draft.FileID = "impostor"
	if err := engine.ConfirmDiscardedDraftReclaimed(catalog.Revision, wrong); !errors.Is(err, ErrStale) {
		t.Fatalf("wrong identity accepted: %v", err)
	}
	if after := load(t, engine); after.Revision != catalog.Revision || len(after.RetiredDrafts) != 1 {
		t.Fatalf("rejected confirmation changed the catalog: %+v", after)
	}
	if err := engine.ConfirmDiscardedDraftReclaimed(catalog.Revision, candidate); err != nil {
		t.Fatal(err)
	}
}

func TestBootSequenceRoundTripsAndLegacyCatalogsLoad(t *testing.T) {
	engine, store := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
	apply(t, engine, Normal, Evidence{ActiveFileID: "working", ParkedDraftFileID: "draft"})
	apply(t, engine, Discard, Evidence{ActiveFileID: "working", RetiredFileID: "draft"})
	var record envelope
	if err := json.Unmarshal(store.data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Catalog.BootSequence != 2 || len(record.Catalog.RetiredDrafts) != 1 || record.Catalog.RetiredDrafts[0].DiscardedAtBoot != 2 {
		t.Fatalf("persisted catalog lost boot sequence fields: %+v", record.Catalog)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(record.Catalog.RetiredDrafts[0].marshal(t), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["discardedAtBoot"]; !ok {
		t.Fatalf("discardedAtBoot missing from JSON: %s", record.Catalog.RetiredDrafts[0].marshal(t))
	}
	reopened := &Engine{store: store, binding: engine.binding, key: engine.key}
	if catalog := load(t, reopened); catalog.BootSequence != 2 || catalog.RetiredDrafts[0].DiscardedAtBoot != 2 {
		t.Fatalf("reload lost boot sequence fields: %+v", catalog)
	}

	legacy := load(t, engine)
	legacy.BootSequence = 0
	legacy.RetiredDrafts[0].DiscardedAtBoot = 0
	if err := engine.save(legacy); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(store.data, &raw); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw["catalog"], &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["bootSequence"]; ok {
		t.Fatal("zero boot sequence was not omitted; old catalogs would not match this shape")
	}
	old := load(t, engine)
	if old.BootSequence != 0 || old.RetiredDrafts[0].DiscardedAtBoot != 0 {
		t.Fatalf("old catalog shape did not load with zero fields: %+v", old)
	}
	if candidates := old.ReclaimableDiscardedDrafts(); len(candidates) != 0 {
		t.Fatalf("old discarded draft reclaimable before any counted boot: %+v", candidates)
	}
	apply(t, engine, Normal, Evidence{ActiveFileID: "working-2", RetiredFileID: "working"})
	after := load(t, engine)
	if candidates := after.ReclaimableDiscardedDrafts(); after.BootSequence != 1 || len(candidates) != 1 || candidates[0].Draft.FileID != "draft" {
		t.Fatalf("legacy discarded draft not reclaimable after first counted boot: %+v %+v", after, candidates)
	}
}

func (retired RetiredDraft) marshal(t *testing.T) []byte {
	t.Helper()
	data, err := json.Marshal(retired)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

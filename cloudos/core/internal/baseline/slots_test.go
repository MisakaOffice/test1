package baseline

import (
	"errors"
	"testing"
)

func TestTwoSlotsPublishCumulativeGenerationAndRotate(t *testing.T) {
	engine, _ := testEngine(t)
	for generation := VersionID(1); generation <= 3; generation++ {
		start := prepare(t, engine, StartUpdate)
		if start.Plan.Parent != generation-1 {
			t.Fatalf("draft did not start from latest release: %+v", start.Plan)
		}
		work := artifact("draft-" + generation.ImageName()).FileID
		first := ""
		if generation == 1 {
			first = "legacy"
		}
		if err := engine.Commit(start, Evidence{ActiveFileID: work, RetiredFileID: first}); err != nil {
			t.Fatal(err)
		}
		publish := prepare(t, engine, Publish)
		if publish.Plan.Version != generation || publish.Plan.Parent != 0 || publish.Plan.Source != generation-1 {
			t.Fatalf("wrong cumulative plan: %+v", publish.Plan)
		}
		image, template := artifact(generation.ImageName()), artifact(generation.TemplateName())
		if err := engine.Commit(publish, Evidence{DraftFileID: work, RetiredFileID: work, Image: image, Template: template}); err != nil {
			t.Fatal(err)
		}
		catalog := load(t, engine)
		latest, ok := catalog.SlotVersion(V1)
		if !ok || latest.ID != generation || latest.Parent != 0 || catalog.LatestSlot() != V1 || len(catalog.Versions) != 2 {
			t.Fatalf("unexpected slots after publish: %+v", catalog)
		}
		if base, ok := catalog.Lookup(0); !ok || base.Image.FileID != "base" {
			t.Fatalf("changed V0: %+v", base)
		}
		apply(t, engine, RollbackPrevious, Evidence{})
		if catalog := load(t, engine); catalog.LatestSlot() != V0 || catalog.Published != generation {
			t.Fatalf("V0 selection removed V1: %+v", catalog)
		}
	}
	apply(t, engine, RollbackPrevious, Evidence{})
	if catalog := load(t, engine); catalog.LatestSlot() != V1 || catalog.Latest != 3 {
		t.Fatalf("cannot reselect the updated V1: %+v", catalog)
	}
}

func TestReclaimRequiresExactDetachedGeneration(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft1", RetiredFileID: "legacy"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft1", RetiredFileID: "draft1", Image: artifact("image1"), Template: artifact("blank1")})
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft2"})
	apply(t, engine, Normal, Evidence{ActiveFileID: "working1", ParkedDraftFileID: "draft2"})
	apply(t, engine, Publish, Evidence{DraftFileID: "draft2", ActiveFileID: "working1", Image: artifact("image2"), Template: artifact("blank2")})
	if candidates := load(t, engine).ReclaimableVersions(); len(candidates) != 0 {
		t.Fatalf("active parent is reclaimable: %+v", candidates)
	}
	apply(t, engine, Normal, Evidence{ActiveFileID: "working2", RetiredFileID: "working1"})
	catalog := load(t, engine)
	candidates := catalog.ReclaimableVersions()
	if len(candidates) != 0 {
		t.Fatalf("retained ordinary child parent is reclaimable: %+v", candidates)
	}
	if err := engine.ConfirmOrdinaryReclaimed(catalog.Revision, *catalog.Reclaim); err != nil {
		t.Fatal(err)
	}
	catalog = load(t, engine)
	if candidates := catalog.ReclaimableVersions(); len(candidates) != 0 {
		t.Fatalf("retained published draft still pins its original parent: %+v", candidates)
	}
	publishedDrafts := catalog.ReclaimablePublishedDrafts()
	if len(publishedDrafts) != 2 || publishedDrafts[1].Draft.Parent != 1 {
		t.Fatalf("published draft recovery identity was not retained: %+v", publishedDrafts)
	}
	if err := engine.ConfirmPublishedDraftReclaimed(catalog.Revision, publishedDrafts[1]); err != nil {
		t.Fatal(err)
	}
	catalog = load(t, engine)
	candidates = catalog.ReclaimableVersions()
	if len(candidates) != 1 || candidates[0].ID != 1 {
		t.Fatalf("expected exact withdrawn generation: %+v", candidates)
	}
	wrong := candidates[0]
	wrong.Image.FileID = "impostor"
	if err := engine.ConfirmVersionReclaimed(catalog.Revision, wrong); !errors.Is(err, ErrStale) {
		t.Fatalf("accepted wrong physical identity: %v", err)
	}
	if err := engine.ConfirmVersionReclaimed(catalog.Revision, candidates[0]); err != nil {
		t.Fatal(err)
	}
	if _, ok := load(t, engine).Lookup(1); ok {
		t.Fatal("reclaimed generation still resolves")
	}
}

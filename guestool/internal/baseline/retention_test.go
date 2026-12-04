package baseline

import "testing"

func TestRetentionQueuesOnlyRetiredOrdinaryChildren(t *testing.T) {
	engine, _ := testEngine(t)
	apply(t, engine, Normal, Evidence{ActiveFileID: "first", RetiredFileID: "legacy"})
	if load(t, engine).Reclaim != nil {
		t.Fatal("legacy file must be kept")
	}
	tx := prepare(t, engine, StartUpdate)
	if err := engine.Commit(tx, Evidence{ActiveFileID: "draft", RetiredFileID: "first"}); err != nil {
		t.Fatal(err)
	}
	garbage := load(t, engine).Reclaim
	if garbage == nil || garbage.TxID != tx.ID || garbage.FileID != "first" {
		t.Fatalf("missing exact recovery file: %+v", garbage)
	}
	apply(t, engine, Normal, Evidence{ActiveFileID: "second", ParkedDraftFileID: "draft"})
	if load(t, engine).Reclaim != nil {
		t.Fatal("parked draft must not be recycled")
	}
	apply(t, engine, Discard, Evidence{ActiveFileID: "second", RetiredFileID: "draft"})
	if load(t, engine).Reclaim != nil {
		t.Fatal("intentionally discarded administrator draft must not be recycled automatically")
	}
}

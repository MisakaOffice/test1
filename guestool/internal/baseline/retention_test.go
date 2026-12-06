package baseline

import (
	"bytes"
	"fmt"
	"testing"
)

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

func TestDiscardChecksRetentionBeforeSavingIntent(t *testing.T) {
	for _, test := range []struct {
		name    string
		count   int
		reclaim bool
		allowed bool
	}{
		{"full", maxVersions, false, false},
		{"one slot left", maxVersions - 1, false, true},
		{"one slot left with reclaim", maxVersions - 1, true, false},
		{"two slots left with reclaim", maxVersions - 2, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			engine, store, catalog := discardRetentionFixture(t, test.count)
			if test.reclaim {
				catalog.Reclaim = &RetiredOrdinary{TxID: fmt.Sprintf("%032x", maxVersions+1), FileID: "retired-ordinary"}
			}
			if err := engine.save(catalog); err != nil {
				t.Fatal(err)
			}
			before := bytes.Clone(store.data)
			plan, planErr := engine.Plan(Discard)
			tx, prepareErr := engine.Prepare(Discard)
			if !test.allowed {
				if planErr == nil || prepareErr == nil {
					t.Errorf("discard should be refused before writing: plan=%v prepare=%v", planErr, prepareErr)
				}
				if load(t, engine).Pending != nil || !bytes.Equal(store.data, before) {
					t.Error("refused discard changed the persisted catalog")
				}
				return
			}
			if planErr != nil || prepareErr != nil || tx.Plan != plan {
				t.Fatalf("discard should fit: plan=%v prepare=%v", planErr, prepareErr)
			}
			if err := engine.Commit(tx, Evidence{RetiredFileID: catalog.Draft.FileID}); err != nil {
				t.Fatal(err)
			}
			after := load(t, engine)
			if after.Pending != nil || after.Draft != nil || after.Active != nil || after.Reclaim != nil || len(after.OldOrdinary)+len(after.RetiredDrafts) != maxVersions {
				t.Fatal("discard did not commit at the retention limit")
			}
		})
	}
}

func TestDiscardRetentionLimitPreservesRecoveryOfExistingIntent(t *testing.T) {
	engine, _, catalog := discardRetentionFixture(t, maxVersions)
	tx := Transaction{ID: fmt.Sprintf("%032x", maxVersions+1), Revision: catalog.Revision, Plan: Plan{Action: Discard, Parent: catalog.Draft.Parent}}
	catalog.Pending = &tx
	if err := engine.save(catalog); err != nil {
		t.Fatalf("existing discard intent must remain readable: %v", err)
	}
	if err := engine.Abort(tx, func(Catalog, Transaction) error { return nil }); err != nil {
		t.Fatalf("existing discard intent must remain recoverable: %v", err)
	}
	after := load(t, engine)
	if after.Pending != nil || after.Draft == nil || *after.Draft != *catalog.Draft || len(after.RetiredDrafts) != maxVersions {
		t.Fatal("abort did not preserve the draft and clear the existing intent")
	}
}

func discardRetentionFixture(t *testing.T, count int) (*Engine, *memoryStore, Catalog) {
	t.Helper()
	engine, store := testEngine(t)
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft", RetiredFileID: "legacy"})
	catalog := load(t, engine)
	for index := 1; index <= count; index++ {
		catalog.RetiredDrafts = append(catalog.RetiredDrafts, RetiredDraft{Draft: Draft{ID: fmt.Sprintf("%032x", index), FileID: fmt.Sprintf("retired-draft-%d", index)}})
	}
	return engine, store, catalog
}

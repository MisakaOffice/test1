package baseline

import (
	"errors"
	"slices"
)

func (catalog Catalog) ReclaimableVersions() []Version {
	if catalog.Format != format || catalog.Pending != nil {
		return nil
	}
	pinned := map[VersionID]bool{0: true, catalog.Published: true}
	if catalog.Active != nil {
		pinned[catalog.Active.Parent] = true
	}
	if catalog.Draft != nil {
		pinned[catalog.Draft.Parent] = true
	}
	if catalog.Reclaim != nil {
		pinned[catalog.Reclaim.Parent] = true
	}
	for _, ordinary := range catalog.OldOrdinary {
		pinned[ordinary.Parent] = true
	}
	for _, draft := range catalog.RetiredDrafts {
		pinned[draft.Draft.Parent] = true
	}
	if backup := catalog.LegacyBackup; backup != nil {
		for _, version := range backup.Catalog.Versions {
			pinned[version.ID] = true
		}
	}
	var available []Version
	for _, version := range catalog.Detached {
		if !pinned[version.ID] {
			available = append(available, version)
		}
	}
	return available
}

func (catalog Catalog) ReclaimableOrdinary() []RetiredOrdinary {
	if catalog.Format != format || catalog.Pending != nil {
		return nil
	}
	retired := slices.Clone(catalog.OldOrdinary)
	if catalog.Reclaim != nil {
		retired = append(retired, *catalog.Reclaim)
	}
	return retired
}

func (catalog Catalog) ReclaimableDiscardedDrafts() []RetiredDraft {
	if catalog.Format != format || catalog.Pending != nil || catalog.Draft != nil {
		return nil
	}
	var retired []RetiredDraft
	for _, draft := range catalog.RetiredDrafts {
		if draft.PublishedAs == 0 && catalog.BootSequence > draft.DiscardedAtBoot {
			retired = append(retired, draft)
		}
	}
	return retired
}

func (catalog Catalog) ReclaimablePublishedDrafts() []RetiredDraft {
	if catalog.Format != format || catalog.Pending != nil {
		return nil
	}
	var retired []RetiredDraft
	for _, draft := range catalog.RetiredDrafts {
		if draft.PublishedAs != 0 {
			retired = append(retired, draft)
		}
	}
	return retired
}

func (engine *Engine) ConfirmVersionReclaimed(revision uint64, version Version) error {
	return engine.confirmReclaim(revision, func(catalog *Catalog) bool {
		if !slices.Contains(catalog.ReclaimableVersions(), version) {
			return false
		}
		index := slices.Index(catalog.Detached, version)
		catalog.Detached = slices.Delete(catalog.Detached, index, index+1)
		return true
	})
}

func (engine *Engine) ConfirmOrdinaryReclaimed(revision uint64, ordinary RetiredOrdinary) error {
	return engine.confirmReclaim(revision, func(catalog *Catalog) bool {
		if catalog.Reclaim != nil && *catalog.Reclaim == ordinary {
			catalog.Reclaim = nil
			return true
		}
		index := slices.Index(catalog.OldOrdinary, ordinary)
		if index < 0 {
			return false
		}
		catalog.OldOrdinary = slices.Delete(catalog.OldOrdinary, index, index+1)
		if catalog.PreviousBase != nil && catalog.PreviousBase.TxID == ordinary.TxID {
			catalog.PreviousBase = nil
		}
		return true
	})
}

func (engine *Engine) ConfirmPublishedDraftReclaimed(revision uint64, draft RetiredDraft) error {
	return engine.confirmReclaim(revision, func(catalog *Catalog) bool {
		if !slices.Contains(catalog.ReclaimablePublishedDrafts(), draft) {
			return false
		}
		index := slices.Index(catalog.RetiredDrafts, draft)
		catalog.RetiredDrafts = slices.Delete(catalog.RetiredDrafts, index, index+1)
		return true
	})
}

func (engine *Engine) ConfirmDiscardedDraftReclaimed(revision uint64, draft RetiredDraft) error {
	return engine.confirmReclaim(revision, func(catalog *Catalog) bool {
		if !slices.Contains(catalog.ReclaimableDiscardedDrafts(), draft) {
			return false
		}
		index := slices.Index(catalog.RetiredDrafts, draft)
		catalog.RetiredDrafts = slices.Delete(catalog.RetiredDrafts, index, index+1)
		return true
	})
}

func (engine *Engine) confirmReclaim(revision uint64, forget func(*Catalog) bool) error {
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	if catalog.Pending != nil {
		return ErrPending
	}
	if catalog.Format != format || catalog.Revision != revision || catalog.Revision == ^uint64(0) || !forget(&catalog) {
		return ErrStale
	}
	catalog.Revision++
	return engine.save(catalog)
}

func (engine *Engine) Abort(transaction Transaction, verifyRestored func(Catalog, Transaction) error) error {
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	if catalog.Pending == nil || *catalog.Pending != transaction {
		return ErrStale
	}
	if verifyRestored == nil || catalog.Revision == ^uint64(0) {
		return ErrPending
	}
	verification, err := engine.Load()
	if err != nil {
		return err
	}
	if err := verifyRestored(verification, transaction); err != nil {
		return errors.Join(ErrPending, err)
	}
	catalog.Pending = nil
	catalog.PendingRelease = nil
	catalog.Revision++
	if catalog.Format == format && transaction.Plan.Version > catalog.LastGeneration {
		catalog.LastGeneration = transaction.Plan.Version
	}
	return engine.save(catalog)
}

func (engine *Engine) FinalizeMigration(revision uint64, verifyIndependentBackup func(Catalog) error) error {
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	if catalog.Pending != nil {
		return ErrPending
	}
	backup := catalog.LegacyBackup
	if catalog.Format != format || catalog.Revision != revision || revision == ^uint64(0) || backup == nil {
		return ErrStale
	}
	if verifyIndependentBackup == nil {
		return errors.New("verify an independently restorable legacy backup before releasing migration pins")
	}
	verification, err := engine.Load()
	if err != nil {
		return err
	}
	if err := verifyIndependentBackup(verification); err != nil {
		return err
	}
	catalog.LegacyBackup = nil
	catalog.Revision++
	return engine.save(catalog)
}

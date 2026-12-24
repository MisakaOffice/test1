package baseline

import (
	"errors"
	"slices"
)

// compactBasePlan describes replacing the V0 file with a compacted copy. The
// old file digest is BaseDigest and the compacted file digest is ImageDigest;
// the lineage recorded by Lineage() does not change.
func (catalog Catalog) compactBasePlan(oldDigest, newDigest [32]byte) (Plan, error) {
	if catalog.IsLegacy() {
		return Plan{}, ErrMigrationRequired
	}
	if catalog.Revision == ^uint64(0) {
		return Plan{}, errors.New("baseline revision limit reached")
	}
	if catalog.Draft != nil || catalog.Persistent() {
		return Plan{}, errors.New("resolve or discard the update draft before compacting V0")
	}
	if catalog.Reclaim != nil {
		return Plan{}, errors.New("reclaim the retired active layer before compacting V0")
	}
	if catalog.PreviousBase != nil {
		return Plan{}, errors.New("the previous V0 is still retained; reclaim or roll back the earlier compaction first")
	}
	if oldDigest == [32]byte{} || oldDigest != catalog.Versions[0].Image.ContentDigest {
		return Plan{}, errors.New("compaction requires the exact verified digest of the current V0 file")
	}
	if newDigest == [32]byte{} || newDigest == oldDigest {
		return Plan{}, errors.New("compacted V0 must have a distinct non-zero digest")
	}
	if len(catalog.Detached)+len(catalog.OldOrdinary)+len(catalog.RetiredDrafts)+1 > maxVersions {
		return Plan{}, errors.New("too many retained baseline files; verify and reclaim eligible files before compacting")
	}
	return Plan{Action: CompactBase, BaseDigest: oldDigest, ImageDigest: newDigest}, nil
}

func (catalog Catalog) compactBaseRollbackPlan() (Plan, error) {
	if catalog.IsLegacy() {
		return Plan{}, ErrMigrationRequired
	}
	if catalog.Revision == ^uint64(0) {
		return Plan{}, errors.New("baseline revision limit reached")
	}
	previous := catalog.PreviousBase
	if previous == nil || catalog.retiredBaseIndex() < 0 {
		return Plan{}, errors.New("no retained previous V0 to roll back to")
	}
	if catalog.Draft != nil || catalog.Persistent() {
		return Plan{}, errors.New("resolve or discard the update draft before rolling back V0 compaction")
	}
	return Plan{Action: RollbackCompactBase, BaseDigest: catalog.Versions[0].Image.ContentDigest, ImageDigest: previous.Image.ContentDigest}, nil
}

func (catalog Catalog) retiredBaseIndex() int {
	previous := catalog.PreviousBase
	if previous == nil {
		return -1
	}
	return slices.Index(catalog.OldOrdinary, RetiredOrdinary{TxID: previous.TxID, FileID: previous.Image.FileID})
}

func (catalog Catalog) validatePreviousBase() error {
	previous := catalog.PreviousBase
	if previous == nil {
		return nil
	}
	if !validID(previous.TxID) || !previous.Image.valid() || catalog.retiredBaseIndex() < 0 ||
		previous.Image.ContentDigest == catalog.Versions[0].Image.ContentDigest || catalog.BaseLineage == [32]byte{} {
		return ErrInvalid
	}
	return nil
}

func (engine *Engine) PlanCompactBase(oldDigest, newDigest [32]byte) (Plan, error) {
	return engine.preview(func(catalog Catalog) (Plan, error) { return catalog.compactBasePlan(oldDigest, newDigest) })
}

func (engine *Engine) PrepareCompactBase(oldDigest, newDigest [32]byte) (Transaction, error) {
	return engine.prepare(func(catalog Catalog) (Plan, error) { return catalog.compactBasePlan(oldDigest, newDigest) })
}

func (engine *Engine) PlanCompactBaseRollback() (Plan, error) {
	return engine.preview(Catalog.compactBaseRollbackPlan)
}

func (engine *Engine) PrepareCompactBaseRollback() (Transaction, error) {
	return engine.prepare(Catalog.compactBaseRollbackPlan)
}

func (catalog *Catalog) finishCompactBase(transaction Transaction, evidence Evidence) error {
	plan := transaction.Plan
	old := catalog.Versions[0].Image
	seen, _ := catalog.identities()
	if !evidence.Image.valid() || seen[evidence.Image.FileID] || evidence.Image.ContentDigest != plan.ImageDigest {
		return errors.New("compacted V0 must be a fresh file with the previewed digest")
	}
	want := Evidence{Image: evidence.Image, RetiredFileID: old.FileID}
	if evidence != want {
		return errors.New("P4 evidence does not match the pending V0 compaction")
	}
	if catalog.BaseLineage == [32]byte{} {
		catalog.BaseLineage = old.ContentDigest
	}
	catalog.PreviousBase = &RetiredBase{TxID: transaction.ID, Image: old}
	catalog.replaceBaseEvidence(evidence.Image)
	catalog.OldOrdinary = append(catalog.OldOrdinary, RetiredOrdinary{TxID: transaction.ID, FileID: old.FileID})
	return nil
}

func (catalog *Catalog) finishCompactBaseRollback(transaction Transaction, evidence Evidence) error {
	previous := catalog.PreviousBase
	index := catalog.retiredBaseIndex()
	if previous == nil || index < 0 {
		return errors.New("no retained previous V0 to roll back to")
	}
	if !evidence.Image.valid() || evidence.Image.FileID != previous.Image.FileID || evidence.Image.ContentDigest != previous.Image.ContentDigest || evidence != (Evidence{Image: evidence.Image, RetiredFileID: catalog.Versions[0].Image.FileID}) {
		return errors.New("P4 evidence does not match the pending V0 compaction rollback")
	}
	catalog.replaceBaseEvidence(evidence.Image)
	catalog.OldOrdinary = slices.Delete(catalog.OldOrdinary, index, index+1)
	catalog.PreviousBase = nil
	return nil
}

func (catalog *Catalog) replaceBaseEvidence(image Artifact) {
	catalog.Versions[0].Image = image
	if backup := catalog.LegacyBackup; backup != nil {
		backup.Catalog.Versions[0].Image = image
	}
}

// AbortCompactBase clears a pending CompactBase intent after the caller has
// verified that base.vhdx is still the original file and no stage file remains.
func (engine *Engine) AbortCompactBase(transaction Transaction) error {
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	if catalog.Pending == nil || *catalog.Pending != transaction || transaction.Plan.Action != CompactBase {
		return ErrStale
	}
	if catalog.Revision == ^uint64(0) {
		return ErrPending
	}
	catalog.Pending = nil
	catalog.PendingRelease = nil
	catalog.Revision++
	return engine.save(catalog)
}

// Rebind re-signs the catalog under a new binding (for example after the seal
// generation changed) without changing its revision.
func (engine *Engine) Rebind(next Binding) error {
	if !validField(next.Installation) || !validField(next.SealGeneration) {
		return ErrInvalid
	}
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	catalog.Binding = next
	if backup := catalog.LegacyBackup; backup != nil {
		backup.Catalog.Binding = next
	}
	engine.binding = next
	return engine.save(catalog)
}

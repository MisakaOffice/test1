package baseline

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

type catalogStore interface {
	read() ([]byte, error)
	write([]byte) error
}

type Engine struct {
	store    catalogStore
	binding  Binding
	key      [32]byte
	systemID string
}

type envelope struct {
	Catalog Catalog `json:"catalog"`
	MAC     string  `json:"mac"`
}

func (engine *Engine) signature(data []byte, version int) []byte {
	mac := hmac.New(sha256.New, engine.key[:])
	_, _ = fmt.Fprintf(mac, "cloudos/baseline-catalog/v%d\x00", version)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func (engine *Engine) Load() (Catalog, error) {
	data, err := engine.store.read()
	if err != nil {
		return Catalog{}, err
	}
	var record envelope
	if len(data) > maxCatalog || json.Unmarshal(data, &record) != nil || record.Catalog.Binding != engine.binding {
		return Catalog{}, ErrInvalid
	}
	content, err := json.Marshal(record.Catalog)
	if err != nil {
		return Catalog{}, ErrInvalid
	}
	mac, err := hex.DecodeString(record.MAC)
	if err != nil || !hmac.Equal(mac, engine.signature(content, record.Catalog.Format)) {
		return Catalog{}, ErrInvalid
	}
	canonical, err := json.Marshal(envelope{record.Catalog, hex.EncodeToString(mac)})
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return Catalog{}, ErrInvalid
	}
	if err := record.Catalog.validate(); err != nil {
		return Catalog{}, err
	}
	if engine.systemID != "" && !record.Catalog.matchesSystem(engine.systemID) {
		return Catalog{}, ErrInvalid
	}
	return record.Catalog, nil
}

func (engine *Engine) save(catalog Catalog) error {
	if err := catalog.validate(); err != nil {
		return err
	}
	content, err := json.Marshal(catalog)
	if err != nil {
		return err
	}
	data, err := json.Marshal(envelope{catalog, hex.EncodeToString(engine.signature(content, catalog.Format))})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxCatalog {
		return ErrInvalid
	}
	if err := engine.store.write(data); err != nil {
		return fmt.Errorf("persist baseline catalog: %w", err)
	}
	actual, err := engine.store.read()
	if err != nil || !bytes.Equal(actual, data) {
		return errors.Join(errors.New("cannot confirm persisted baseline catalog"), err)
	}
	return nil
}

func (engine *Engine) Initialize(base, blank Artifact, legacyActiveFileID string) error {
	return engine.InitializeWithLineage(base, blank, legacyActiveFileID, base.ContentDigest)
}

// InitializeWithLineage initializes a fresh catalog whose V0 lineage may differ
// from the V0 file digest, for example a first install from a compacted V0
// bundle whose release history names the original lineage. A zero lineage
// means the V0 file digest.
func (engine *Engine) InitializeWithLineage(base, blank Artifact, legacyActiveFileID string, lineage [32]byte) error {
	if _, err := engine.Load(); err == nil {
		return errors.New("baseline catalog is already initialized")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	catalog := Catalog{Format: format, Binding: engine.binding, Versions: []Version{{Image: base, Template: blank}}}
	if lineage != [32]byte{} && lineage != base.ContentDigest {
		catalog.BaseLineage = lineage
	}
	if legacyActiveFileID != "" {
		catalog.Active = &WorkingLayer{Role: LegacyRole, FileID: legacyActiveFileID}
	}
	return engine.save(catalog)
}

func (engine *Engine) Plan(action Action) (Plan, error) {
	return engine.preview(func(catalog Catalog) (Plan, error) { return engine.actionPlan(catalog, action) })
}

func (engine *Engine) preview(plan func(Catalog) (Plan, error)) (Plan, error) {
	catalog, err := engine.Load()
	if err != nil {
		return Plan{}, err
	}
	if catalog.Pending != nil {
		return Plan{}, ErrPending
	}
	return plan(catalog)
}

func (engine *Engine) Prepare(action Action) (Transaction, error) {
	return engine.prepare(func(catalog Catalog) (Plan, error) { return engine.actionPlan(catalog, action) })
}

func (engine *Engine) prepare(makePlan func(Catalog) (Plan, error)) (Transaction, error) {
	return engine.prepareRelease(makePlan, nil)
}

func (engine *Engine) prepareRelease(makePlan func(Catalog) (Plan, error), release *imagerelease.History) (Transaction, error) {
	catalog, err := engine.Load()
	if err != nil {
		return Transaction{}, err
	}
	if catalog.Pending != nil {
		return Transaction{}, ErrPending
	}
	plan, err := makePlan(catalog)
	if err != nil {
		return Transaction{}, err
	}
	id, err := randomID()
	if err != nil {
		return Transaction{}, err
	}
	transaction := Transaction{ID: id, Revision: catalog.Revision, Plan: plan}
	catalog.Pending = &transaction
	catalog.PendingRelease = cloneRelease(release)
	if err := engine.save(catalog); err != nil {
		return Transaction{}, err
	}
	return transaction, nil
}

func (engine *Engine) Commit(transaction Transaction, evidence Evidence) error {
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	if catalog.Pending == nil || *catalog.Pending != transaction {
		return ErrStale
	}
	var finishErr error
	switch transaction.Plan.Action {
	case Migrate:
		finishErr = catalog.finishMigration(transaction, evidence)
	case RollbackMigration:
		finishErr = catalog.finishMigrationRollback(transaction, evidence)
	case Import:
		finishErr = catalog.finishImport(transaction, evidence)
	case CompactBase:
		finishErr = catalog.finishCompactBase(transaction, evidence)
	case RollbackCompactBase:
		finishErr = catalog.finishCompactBaseRollback(transaction, evidence)
	default:
		if catalog.IsLegacy() {
			return errors.Join(ErrPending, ErrMigrationRequired)
		}
		finishErr = catalog.finish(transaction, evidence)
		if finishErr == nil && transaction.Plan.Action.Publishes() {
			finishErr = catalog.appendRelease(transaction, engine.systemID, evidence.Image.ContentDigest)
		}
	}
	if finishErr != nil {
		return errors.Join(ErrPending, finishErr)
	}
	catalog.Pending = nil
	catalog.PendingRelease = nil
	catalog.Revision++
	if err := catalog.validate(); err != nil {
		return errors.Join(ErrPending, errors.New("P4 evidence would introduce an invalid catalog"), err)
	}
	return engine.save(catalog)
}

func (catalog *Catalog) finish(transaction Transaction, evidence Evidence) error {
	plan := transaction.Plan
	active, draft := catalog.Active, catalog.Draft
	activeID, draftID := "", ""
	activeDraft := active != nil && active.Role == DraftRole
	if active != nil {
		activeID = active.FileID
	}
	if draft != nil {
		draftID = draft.FileID
	}
	want := Evidence{}
	newActive := func(role Role, id string) {
		catalog.Active = &WorkingLayer{Role: role, Parent: plan.Parent, FileID: id}
	}
	switch plan.Action {
	case Normal, StartUpdate, StartPersistent:
		seen, _ := catalog.identities()
		if !validField(evidence.ActiveFileID) || seen[evidence.ActiveFileID] {
			return errors.New("new active layer must have a fresh file identity")
		}
		want.ActiveFileID = evidence.ActiveFileID
		if draft != nil {
			want.ParkedDraftFileID = draftID
		}
		if !activeDraft {
			want.RetiredFileID = activeID
		}
		if plan.Action == StartUpdate {
			catalog.Draft = &Draft{ID: transaction.ID, Parent: plan.Parent, FileID: evidence.ActiveFileID}
			newActive(DraftRole, evidence.ActiveFileID)
		} else if plan.Action == StartPersistent {
			newActive(PersistentRole, evidence.ActiveFileID)
		} else {
			newActive(NormalRole, evidence.ActiveFileID)
		}
	case ResumePersistent:
		want.ActiveFileID = activeID
	case PublishPersistent, DiscardPersistent:
		want.RetiredFileID = activeID
		if plan.Action == PublishPersistent {
			if !catalog.freshArtifacts(evidence) {
				return errors.New("persistent publication requires fresh image and template identities")
			}
			want.Image, want.Template = evidence.Image, evidence.Template
			catalog.withdrawVersion()
			catalog.installVersion(plan.Version, evidence)
		}
		catalog.OldOrdinary = append(catalog.OldOrdinary, RetiredOrdinary{TxID: transaction.ID, FileID: activeID, Parent: active.Parent})
		catalog.Active = nil
	case Resume:
		want.ActiveFileID = draftID
		if !activeDraft {
			want.RetiredFileID = activeID
		}
		newActive(DraftRole, draftID)
	case Publish:
		if evidence.DraftFileID != draftID || !catalog.freshArtifacts(evidence) {
			return errors.New("publication requires exact draft identity and fresh cumulative image/template identities")
		}
		want.Image, want.Template, want.DraftFileID = evidence.Image, evidence.Template, draftID
		retired := RetiredDraft{Draft: *draft, PublishedAs: plan.Version}
		if activeDraft {
			want.RetiredFileID = draftID
			retired.MovedBy = transaction.ID
			catalog.Active = nil
		} else {
			want.ActiveFileID = activeID
		}
		catalog.RetiredDrafts = append(catalog.RetiredDrafts, retired)
		catalog.withdrawVersion()
		catalog.installVersion(plan.Version, evidence)
		catalog.Draft = nil
	case Discard:
		want.RetiredFileID = draftID
		catalog.RetiredDrafts = append(catalog.RetiredDrafts, RetiredDraft{Draft: *draft, MovedBy: transaction.ID, DiscardedAtBoot: catalog.BootSequence})
		if activeDraft {
			catalog.Active = nil
		} else {
			want.ActiveFileID = activeID
		}
		catalog.Draft = nil
	case RollbackPrevious:
		catalog.Latest = plan.Version
	}
	if evidence != want {
		return errors.New("P4 evidence does not match the pending baseline transaction")
	}
	if plan.Action.Boots() {
		if catalog.BootSequence == ^uint64(0) {
			return errors.New("baseline boot sequence limit reached")
		}
		catalog.BootSequence++
	}
	if plan.Action != RollbackPrevious {
		if catalog.Reclaim != nil {
			catalog.OldOrdinary = append(catalog.OldOrdinary, *catalog.Reclaim)
		}
		catalog.Reclaim = nil
		if active != nil && active.Role == NormalRole && !catalog.legacyActive(active.FileID) && evidence.RetiredFileID == active.FileID && plan.Action.Boots() {
			catalog.Reclaim = &RetiredOrdinary{TxID: transaction.ID, FileID: active.FileID, Parent: active.Parent}
		}
	}
	return nil
}

func randomID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]), nil
}

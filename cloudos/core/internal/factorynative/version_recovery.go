package factorynative

import (
	"errors"
	"fmt"
	"maps"

	"clouddesktop/cloudos/core/internal/baseline"
)

type versionRecoveryMove struct {
	from, to, id string
	newChild     bool
}

func planVersionRecovery(catalog baseline.Catalog, observed map[string]string) ([]versionRecoveryMove, error) {
	transaction := catalog.Pending
	if transaction == nil || catalog.IsLegacy() {
		return nil, baseline.ErrPending
	}
	files := maps.Clone(observed)
	stage, retired := transaction.StageName(), transaction.RetiredName()
	var activeID, draftID, draftName string
	if catalog.Active != nil {
		activeID = catalog.Active.FileID
	}
	if catalog.Draft != nil {
		draftName, draftID = catalog.Draft.Name(), catalog.Draft.FileID
	}
	activeDraft := draftID != "" && activeID == draftID
	var moves []versionRecoveryMove
	move := func(from, to, id string, newChild bool) error {
		if id == "" || files[from] != id || files[to] != "" {
			return fmt.Errorf("cannot safely restore %s from %s", to, from)
		}
		moves = append(moves, versionRecoveryMove{from, to, id, newChild})
		files[to] = id
		delete(files, from)
		return nil
	}
	catchUnexpected := errors.New("working file identities do not match any safe state of the pending baseline transaction")
	switch transaction.Plan.Action {
	case baseline.Normal, baseline.StartUpdate, baseline.StartPersistent:
		backup := retired
		if activeDraft {
			backup = draftName
		}
		if files[activeName] != activeID {
			if files[backup] != activeID {
				return nil, catchUnexpected
			}
			if active := files[activeName]; active != "" {
				if registeredFileID(catalog, active) {
					return nil, catchUnexpected
				}
				if err := move(activeName, stage, active, true); err != nil {
					return nil, err
				}
			}
			if activeID != "" {
				if err := move(backup, activeName, activeID, false); err != nil {
					return nil, err
				}
			}
		}
	case baseline.Resume:
		if !activeDraft && files[activeName] != activeID {
			if files[activeName] != "" {
				if err := move(activeName, draftName, draftID, false); err != nil {
					return nil, err
				}
			}
			if activeID != "" {
				if err := move(retired, activeName, activeID, false); err != nil {
					return nil, err
				}
			}
		}
	case baseline.Publish, baseline.Discard:
		if (activeDraft || transaction.Plan.Action == baseline.Discard) && files[catalog.DraftPath()] != draftID {
			if err := move(retired, catalog.DraftPath(), draftID, false); err != nil {
				return nil, err
			}
		}
	case baseline.PublishPersistent, baseline.DiscardPersistent:
		if !catalog.Persistent() {
			return nil, catchUnexpected
		}
		if files[activeName] != activeID {
			if err := move(retired, activeName, activeID, false); err != nil {
				return nil, err
			}
		}
	case baseline.ResumePersistent, baseline.RollbackPrevious:
	default:
		return nil, baseline.ErrPending
	}
	if activeDraft {
		draftID = ""
	}
	if files[activeName] != activeID || files[draftName] != draftID || files[retired] != "" {
		return nil, catchUnexpected
	}
	return moves, nil
}

func registeredFileID(catalog baseline.Catalog, id string) bool {
	if catalog.Active != nil && catalog.Active.FileID == id || catalog.Draft != nil && catalog.Draft.FileID == id ||
		catalog.Reclaim != nil && catalog.Reclaim.FileID == id || catalog.MigratedActiveID == id {
		return true
	}
	for _, versions := range [][]baseline.Version{catalog.Versions, catalog.Detached} {
		for _, version := range versions {
			if version.Image.FileID == id || version.Template.FileID == id {
				return true
			}
		}
	}
	for _, item := range catalog.OldOrdinary {
		if item.FileID == id {
			return true
		}
	}
	for _, item := range catalog.RetiredDrafts {
		if item.Draft.FileID == id {
			return true
		}
	}
	return catalog.LegacyBackup != nil && registeredFileID(catalog.LegacyBackup.Catalog, id)
}

package baseline

import (
	"errors"
	"fmt"
	"strconv"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

type RetiredDraft struct {
	Draft           Draft     `json:"draft"`
	MovedBy         string    `json:"movedBy,omitempty"`
	PublishedAs     VersionID `json:"publishedAs,omitempty"`
	DiscardedAtBoot uint64    `json:"discardedAtBoot,omitempty"`
}

func (retired RetiredDraft) Name() string {
	if retired.MovedBy != "" {
		return "retired-" + retired.MovedBy + ".vhdx"
	}
	return retired.Draft.Name()
}

func (catalog Catalog) IsLegacy() bool { return catalog.Format == legacyFormat }

func (catalog Catalog) legacyActive(id string) bool {
	return id != "" && catalog.MigratedActiveID == id
}

func (catalog Catalog) Lookup(id VersionID) (Version, bool) {
	if version, ok := catalog.localVersion(id); ok {
		return version, true
	}
	if catalog.LegacyBackup != nil {
		return catalog.LegacyBackup.Catalog.Lookup(id)
	}
	return Version{}, false
}

func (catalog Catalog) localVersion(id VersionID) (Version, bool) {
	for _, versions := range [][]Version{catalog.Versions, catalog.Detached} {
		for _, version := range versions {
			if version.ID == id {
				return version, true
			}
		}
	}
	return Version{}, false
}

func (catalog Catalog) LatestSlot() Slot {
	if catalog.IsLegacy() || catalog.Latest != 0 && catalog.Latest != catalog.Published {
		return ""
	}
	if catalog.Latest == 0 {
		return V0
	}
	return V1
}

func (catalog Catalog) SlotVersion(slot Slot) (Version, bool) {
	switch slot {
	case V0:
		return catalog.Lookup(0)
	case V1:
		if !catalog.IsLegacy() && catalog.Published != 0 {
			return catalog.Lookup(catalog.Published)
		}
	}
	return Version{}, false
}

func (catalog Catalog) identities() (map[string]bool, bool) {
	seen := map[string]bool{}
	parents := map[VersionID]bool{}
	register := func(id string) bool {
		if !validField(id) || seen[id] {
			return false
		}
		seen[id] = true
		return true
	}
	registerVersion := func(version Version) bool {
		if parents[version.ID] || version.ID > catalog.LastGeneration || !version.Image.valid() || !version.Template.valid() ||
			!register(version.Image.FileID) || !register(version.Template.FileID) {
			return false
		}
		parents[version.ID] = true
		return true
	}
	for _, versions := range [][]Version{catalog.Versions, catalog.Detached} {
		for _, version := range versions {
			if version.Parent != 0 || !registerVersion(version) {
				return nil, false
			}
		}
	}
	if backup := catalog.LegacyBackup; backup != nil {
		if backup.Catalog.Binding != catalog.Binding || backup.Catalog.Pending != nil || backup.Catalog.Draft != nil || backup.Catalog.validateLegacy() != nil ||
			backup.Catalog.Versions[0] != catalog.Versions[0] || backup.MigratedRevision <= backup.Catalog.Revision || backup.MigratedRevision > catalog.Revision {
			return nil, false
		}
		if active := backup.Catalog.Active; (active == nil && catalog.MigratedActiveID != "") || (active != nil && active.FileID != catalog.MigratedActiveID) {
			return nil, false
		}
		for _, version := range backup.Catalog.Versions[1:] {
			if version.ID == 1 && len(backup.Catalog.Versions) == 2 {
				if current, exists := catalog.localVersion(1); exists && current == version {
					continue
				}
			}
			if !registerVersion(version) {
				return nil, false
			}
		}
		if retired := backup.Catalog.Reclaim; retired != nil && !register(retired.FileID) {
			return nil, false
		}
	}
	if id := catalog.MigratedActiveID; id != "" && (catalog.Active == nil || id != catalog.Active.FileID) && !register(id) {
		return nil, false
	}
	names := map[string]bool{}
	registerNamed := func(name, id string, parent VersionID) bool {
		if names[name] || !parents[parent] || !register(id) {
			return false
		}
		names[name] = true
		return true
	}
	for _, retired := range catalog.OldOrdinary {
		if !validID(retired.TxID) || !registerNamed(retired.Name(), retired.FileID, retired.Parent) {
			return nil, false
		}
	}
	if retired := catalog.Reclaim; retired != nil && (!validID(retired.TxID) || !registerNamed(retired.Name(), retired.FileID, retired.Parent)) {
		return nil, false
	}
	for _, retired := range catalog.RetiredDrafts {
		if !validID(retired.Draft.ID) || retired.MovedBy != "" && !validID(retired.MovedBy) || retired.PublishedAs > catalog.LastGeneration ||
			retired.PublishedAs != 0 && retired.PublishedAs <= retired.Draft.Parent || retired.DiscardedAtBoot > catalog.BootSequence ||
			retired.PublishedAs != 0 && retired.DiscardedAtBoot != 0 || !registerNamed(retired.Name(), retired.Draft.FileID, retired.Draft.Parent) {
			return nil, false
		}
	}
	if draft := catalog.Draft; draft != nil && (!validID(draft.ID) || !registerNamed(draft.Name(), draft.FileID, draft.Parent)) {
		return nil, false
	}
	if active := catalog.Active; active != nil {
		if !parents[active.Parent] {
			return nil, false
		}
		switch active.Role {
		case PersistentRole:
			if catalog.Draft != nil || active.Parent != catalog.Latest || !register(active.FileID) {
				return nil, false
			}
		case NormalRole:
			if !register(active.FileID) {
				return nil, false
			}
		case LegacyRole:
			if active.Parent != 0 || !register(active.FileID) {
				return nil, false
			}
		case DraftRole:
			if catalog.Draft == nil || active.FileID != catalog.Draft.FileID || active.Parent != catalog.Draft.Parent {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return seen, true
}

func (catalog Catalog) validate() error {
	if catalog.IsLegacy() {
		return catalog.validateLegacy()
	}
	if catalog.Format != format || !validField(catalog.Binding.Installation) || !validField(catalog.Binding.SealGeneration) ||
		catalog.LastGeneration > maxGeneration || len(catalog.Versions) < 1 || len(catalog.Versions) > 2 || catalog.Versions[0].ID != 0 ||
		(catalog.Published != 0) != (len(catalog.Versions) == 2) || len(catalog.Versions) == 2 && catalog.Versions[1].ID != catalog.Published ||
		catalog.LatestSlot() == "" || len(catalog.Detached)+len(catalog.OldOrdinary)+len(catalog.RetiredDrafts) > maxVersions {
		return ErrInvalid
	}
	if _, ok := catalog.identities(); !ok {
		return ErrInvalid
	}
	if catalog.Release != nil {
		head, ok := catalog.Release.Latest()
		if !ok || catalog.Published == 0 || matchRelease(*catalog.Release, head.SystemID, catalog.Lineage(), catalog.Versions[1].Image.ContentDigest) != nil {
			return ErrInvalid
		}
	}
	if err := catalog.validatePreviousBase(); err != nil {
		return err
	}
	if catalog.PendingRelease != nil && (catalog.Pending == nil || catalog.Pending.Plan.Action != Import) {
		return ErrInvalid
	}
	if transaction := catalog.Pending; transaction != nil {
		plan, err := catalog.planForIntent(transaction.Plan)
		if err != nil || !validID(transaction.ID) || transaction.Revision != catalog.Revision || plan != transaction.Plan {
			return ErrInvalid
		}
	}
	return nil
}

func (catalog Catalog) planForIntent(intent Plan) (Plan, error) {
	switch intent.Action {
	case Import:
		return catalog.importPlan(ImportRequest{BaseDigest: intent.BaseDigest, ImageDigest: intent.ImageDigest, Default: intent.Default, AllowDropV1: intent.AllowDropV1, Release: catalog.PendingRelease})
	case RollbackMigration:
		return catalog.migrationRollbackPlan()
	case CompactBase:
		return catalog.compactBasePlan(intent.BaseDigest, intent.ImageDigest)
	case RollbackCompactBase:
		return catalog.compactBaseRollbackPlan()
	case Publish, PublishPersistent:
		plan, err := catalog.plan(intent.Action)
		if intent.SystemID != "" && (!imagerelease.ValidSystemID(intent.SystemID) || !catalog.matchesSystem(intent.SystemID)) {
			return Plan{}, ErrInvalid
		}
		plan.SystemID = intent.SystemID
		return plan, err
	default:
		return catalog.plan(intent.Action)
	}
}

func (catalog Catalog) nextGeneration() (VersionID, error) {
	if catalog.LastGeneration >= maxGeneration {
		return 0, errors.New("baseline physical generation limit reached")
	}
	return catalog.LastGeneration + 1, nil
}

func (catalog Catalog) plan(action Action) (Plan, error) {
	if catalog.IsLegacy() {
		return Plan{}, ErrMigrationRequired
	}
	if catalog.Revision == ^uint64(0) {
		return Plan{}, errors.New("baseline revision limit reached")
	}
	plan := Plan{Action: action}
	if catalog.Persistent() != (action == ResumePersistent || action == PublishPersistent || action == DiscardPersistent) {
		return Plan{}, errors.New("持久工作盘与请求不匹配，请先核对不还原模式")
	}
	switch action {
	case Normal, StartPersistent:
		if action == StartPersistent && catalog.Draft != nil {
			return Plan{}, errors.New("请先处理已有更新草稿，再进入不还原模式")
		}
		plan.Parent = catalog.Latest
	case StartUpdate:
		if catalog.Draft != nil {
			return Plan{}, errors.New("an update draft already exists; resume, publish or discard it")
		}
		plan.Parent = catalog.Published
	case Resume, Discard, Publish, ResumePersistent, PublishPersistent, DiscardPersistent:
		if catalog.Persistent() {
			plan.Parent = catalog.Active.Parent
		} else if catalog.Draft == nil {
			return Plan{}, errors.New("no registered update draft")
		} else {
			plan.Parent = catalog.Draft.Parent
		}
		if (action == Discard || action == DiscardPersistent) && catalog.Pending == nil {
			needed := len(catalog.Detached) + len(catalog.OldOrdinary) + len(catalog.RetiredDrafts) + 1
			if catalog.Reclaim != nil {
				needed++
			}
			if needed > maxVersions {
				return Plan{}, errors.New("too many retained baseline files; verify and reclaim eligible files before discarding")
			}
		}
		if action.Publishes() {
			if plan.Parent != catalog.Published {
				if catalog.Persistent() {
					return Plan{}, errors.New("V0 工作盘不能覆盖已有的 V1 还原点")
				}
				return Plan{}, errors.New("the update draft is not based on the latest released generation")
			}
			if catalog.Release != nil && len(catalog.Release.Records) >= imagerelease.MaxRecords {
				return Plan{}, errors.New("release history limit reached")
			}
			if len(catalog.Detached)+len(catalog.OldOrdinary)+len(catalog.RetiredDrafts)+2 > maxVersions {
				return Plan{}, errors.New("too many retained baseline files; verify and reclaim detached files before publishing")
			}
			plan.Source, plan.Parent = plan.Parent, 0
			var err error
			plan.Version, err = catalog.nextGeneration()
			return plan, err
		}
	case RollbackPrevious:
		if catalog.Published == 0 {
			return Plan{}, errors.New("V1 is not installed; there is no other slot to select")
		}
		if catalog.Latest == 0 {
			plan.Version = catalog.Published
		}
	default:
		return Plan{}, fmt.Errorf("unknown baseline action %s", strconv.Quote(string(action)))
	}
	return plan, nil
}

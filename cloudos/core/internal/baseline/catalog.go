package baseline

import (
	"errors"
	"fmt"
	"strconv"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

const (
	ActiveName    = "active.vhdx"
	legacyFormat  = 1
	format        = 2
	maxVersions   = 256
	maxGeneration = 999999999
	maxCatalog    = 2 << 20
	maxFieldSize  = 128
)

var (
	ErrInvalid           = errors.New("invalid baseline catalog; offline maintenance required")
	ErrPending           = errors.New("baseline transaction pending; verify disk state before recovery")
	ErrStale             = errors.New("transaction does not match the current pending baseline intent")
	ErrMigrationRequired = errors.New("legacy catalog requires explicit two-slot migration")
)

type Action string

const (
	Normal              Action = "normal"
	StartPersistent     Action = "start-persistent"
	ResumePersistent    Action = "resume-persistent"
	PublishPersistent   Action = "publish-persistent"
	DiscardPersistent   Action = "discard-persistent"
	StartUpdate         Action = "start-update"
	Resume              Action = "resume"
	Publish             Action = "publish"
	Discard             Action = "discard"
	RollbackPrevious    Action = "rollback-previous"
	Migrate             Action = "migrate-two-slot"
	RollbackMigration   Action = "rollback-migration"
	Import              Action = "import-slots"
	CompactBase         Action = "compact-base"
	RollbackCompactBase Action = "rollback-compact-base"
)

type Role string

const (
	LegacyRole     Role = "legacy"
	NormalRole     Role = "normal"
	DraftRole      Role = "draft"
	PersistentRole Role = "persistent"
)

func (catalog Catalog) Persistent() bool {
	return catalog.Active != nil && catalog.Active.Role == PersistentRole
}

func (action Action) Publishes() bool {
	return action == Publish || action == PublishPersistent
}

func (action Action) Boots() bool {
	return action == Normal || action == StartPersistent || action == ResumePersistent || action == StartUpdate || action == Resume
}

type VersionID uint64

type Slot string

const (
	V0 Slot = "V0"
	V1 Slot = "V1"
)

func (id VersionID) ImageName() string {
	if id == 0 {
		return "base.vhdx"
	}
	return fmt.Sprintf("version-%d.vhdx", id)
}

func (id VersionID) TemplateName() string {
	if id == 0 {
		return "blank.vhdx"
	}
	return fmt.Sprintf("blank-%d.vhdx", id)
}

type Binding struct {
	Installation   string `json:"installation"`
	SealGeneration string `json:"sealGeneration"`
}

type Artifact struct {
	FileID        string   `json:"fileId"`
	QuickDigest   [32]byte `json:"quickDigest"`
	ContentDigest [32]byte `json:"contentDigest"`
}

func (artifact Artifact) valid() bool {
	return validField(artifact.FileID) && artifact.QuickDigest != [32]byte{} && artifact.ContentDigest != [32]byte{}
}

type Version struct {
	ID       VersionID `json:"id"`
	Parent   VersionID `json:"parent"`
	Image    Artifact  `json:"image"`
	Template Artifact  `json:"template"`
}

type WorkingLayer struct {
	Role   Role      `json:"role"`
	Parent VersionID `json:"parent"`
	FileID string    `json:"fileId"`
}

type Draft struct {
	ID     string    `json:"id"`
	Parent VersionID `json:"parent"`
	FileID string    `json:"fileId"`
}

func (draft Draft) Name() string { return "draft-" + draft.ID + ".vhdx" }

type Catalog struct {
	Format           int                   `json:"format"`
	Binding          Binding               `json:"binding"`
	Revision         uint64                `json:"revision"`
	Latest           VersionID             `json:"latest"`
	Versions         []Version             `json:"versions"`
	Active           *WorkingLayer         `json:"active,omitempty"`
	Draft            *Draft                `json:"draft,omitempty"`
	Pending          *Transaction          `json:"pending,omitempty"`
	Reclaim          *RetiredOrdinary      `json:"retiredOrdinary,omitempty"`
	Published        VersionID             `json:"published,omitempty"`
	LastGeneration   VersionID             `json:"lastGeneration,omitempty"`
	Detached         []Version             `json:"detached,omitempty"`
	OldOrdinary      []RetiredOrdinary     `json:"oldOrdinary,omitempty"`
	RetiredDrafts    []RetiredDraft        `json:"retiredDrafts,omitempty"`
	LegacyBackup     *LegacyBackup         `json:"legacyBackup,omitempty"`
	MigratedActiveID string                `json:"migratedActiveId,omitempty"`
	Release          *imagerelease.History `json:"release,omitempty"`
	PendingRelease   *imagerelease.History `json:"pendingRelease,omitempty"`
	BootSequence     uint64                `json:"bootSequence,omitempty"`
	BaseLineage      [32]byte              `json:"baseLineage,omitzero"`
	PreviousBase     *RetiredBase          `json:"previousBase,omitempty"`
}

type RetiredOrdinary struct {
	TxID   string    `json:"txId"`
	FileID string    `json:"fileId"`
	Parent VersionID `json:"parent,omitempty"`
}

func (retired RetiredOrdinary) Name() string { return "retired-" + retired.TxID + ".vhdx" }

// RetiredBase records the V0 file that a CompactBase transaction replaced. The
// file itself stays on disk as the OldOrdinary entry with the same TxID until
// it is reclaimed or restored by RollbackCompactBase.
type RetiredBase struct {
	TxID  string   `json:"txId"`
	Image Artifact `json:"image"`
}

func (retired RetiredBase) Name() string { return "retired-" + retired.TxID + ".vhdx" }

// Lineage is the stable identity of the V0 lineage. Compacting V0 changes its
// file digest but never its lineage; catalogs written before compaction derive
// the lineage from the V0 content digest.
func (catalog Catalog) Lineage() [32]byte {
	if catalog.BaseLineage != [32]byte{} {
		return catalog.BaseLineage
	}
	if len(catalog.Versions) == 0 {
		return [32]byte{}
	}
	return catalog.Versions[0].Image.ContentDigest
}

func (catalog Catalog) DraftPath() string {
	if catalog.Draft == nil {
		return ""
	}
	if catalog.Active != nil && catalog.Active.Role == DraftRole {
		return ActiveName
	}
	return catalog.Draft.Name()
}

type Plan struct {
	Action      Action    `json:"action"`
	Version     VersionID `json:"version"`
	Parent      VersionID `json:"parent"`
	Source      VersionID `json:"source,omitempty"`
	Default     Slot      `json:"default,omitempty"`
	BaseDigest  [32]byte  `json:"baseDigest,omitzero"`
	ImageDigest [32]byte  `json:"imageDigest,omitzero"`
	AllowDropV1 bool      `json:"allowDropV1,omitempty"`
	Reuse       bool      `json:"reuse,omitempty"`
	SystemID    string    `json:"systemId,omitempty"`
	ReleaseID   string    `json:"releaseId,omitempty"`
}

type Transaction struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Plan     Plan   `json:"plan"`
}

func (transaction Transaction) StageName() string { return "stage-" + transaction.ID + ".vhdx" }

func (transaction Transaction) RetiredName() string { return "retired-" + transaction.ID + ".vhdx" }

type Evidence struct {
	ActiveFileID      string
	ParkedDraftFileID string
	RetiredFileID     string
	Image             Artifact
	Template          Artifact
	DraftFileID       string
}

func validField(value string) bool {
	if value == "" || len(value) > maxFieldSize {
		return false
	}
	for index := range len(value) {
		if value[index] < 33 || value[index] > 126 {
			return false
		}
	}
	return true
}

func validID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for index := range len(value) {
		char := value[index]
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func (catalog Catalog) legacyIdentities() (map[string]bool, bool) {
	seen := make(map[string]bool, len(catalog.Versions)*2+2)
	register := func(id string) bool {
		if !validField(id) || seen[id] {
			return false
		}
		seen[id] = true
		return true
	}
	if retired := catalog.Reclaim; retired != nil && (!validID(retired.TxID) || !register(retired.FileID)) {
		return nil, false
	}
	for index, version := range catalog.Versions {
		if VersionID(index) != version.ID || (index == 0 && version.Parent != 0) || (index != 0 && version.Parent >= version.ID) ||
			!version.Image.valid() || !version.Template.valid() || !register(version.Image.FileID) || !register(version.Template.FileID) {
			return nil, false
		}
	}
	if draft := catalog.Draft; draft != nil && (!validID(draft.ID) || draft.Parent >= VersionID(len(catalog.Versions)) || !register(draft.FileID)) {
		return nil, false
	}
	if active := catalog.Active; active != nil {
		if active.Parent >= VersionID(len(catalog.Versions)) {
			return nil, false
		}
		switch active.Role {
		case NormalRole:
			if !register(active.FileID) {
				return nil, false
			}
		case LegacyRole:
			if active.Parent != 0 || catalog.Draft != nil || len(catalog.Versions) != 1 || !register(active.FileID) {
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

func (catalog Catalog) validateLegacy() error {
	if catalog.Format != legacyFormat || !validField(catalog.Binding.Installation) || !validField(catalog.Binding.SealGeneration) ||
		len(catalog.Versions) == 0 || len(catalog.Versions) > maxVersions || catalog.Latest >= VersionID(len(catalog.Versions)) {
		return ErrInvalid
	}
	if catalog.Published != 0 || catalog.LastGeneration != 0 || len(catalog.Detached) != 0 || len(catalog.OldOrdinary) != 0 || len(catalog.RetiredDrafts) != 0 || catalog.LegacyBackup != nil || catalog.MigratedActiveID != "" || catalog.Release != nil || catalog.PendingRelease != nil || catalog.BootSequence != 0 ||
		catalog.BaseLineage != [32]byte{} || catalog.PreviousBase != nil {
		return ErrInvalid
	}
	if _, ok := catalog.legacyIdentities(); !ok {
		return ErrInvalid
	}
	if transaction := catalog.Pending; transaction != nil {
		plan, err := catalog.legacyPlan(transaction.Plan.Action)
		if transaction.Plan.Action == Migrate {
			plan, err = catalog.migrationPlan(MigrationRequest{Source: transaction.Plan.Source, Default: transaction.Plan.Default})
		}
		if err != nil || !validID(transaction.ID) || transaction.Revision != catalog.Revision || plan != transaction.Plan {
			return ErrInvalid
		}
	}
	return nil
}

func (catalog Catalog) legacyPlan(action Action) (Plan, error) {
	plan := Plan{Action: action}
	if catalog.Revision == ^uint64(0) {
		return Plan{}, errors.New("baseline revision limit reached")
	}
	switch action {
	case Normal, StartUpdate:
		if action == StartUpdate && catalog.Draft != nil {
			return Plan{}, errors.New("an update draft already exists; resume, publish or discard it")
		}
		plan.Parent = catalog.Latest
	case Resume, Publish, Discard:
		if catalog.Draft == nil {
			return Plan{}, errors.New("no registered update draft")
		}
		plan.Parent = catalog.Draft.Parent
		if action == Publish {
			if catalog.Draft.Parent != catalog.Latest {
				return Plan{}, errors.New("update draft is not based on the selected baseline")
			}
			if len(catalog.Versions) == maxVersions {
				return Plan{}, errors.New("baseline catalog version limit reached")
			}
			plan.Version = VersionID(len(catalog.Versions))
		}
	case RollbackPrevious:
		if catalog.Latest == 0 {
			return Plan{}, errors.New("factory baseline V0 has no previous version")
		}
		plan.Version = catalog.Versions[catalog.Latest].Parent
		plan.Parent = catalog.Versions[plan.Version].Parent
	default:
		return Plan{}, errors.New("unknown baseline action " + strconv.Quote(string(action)))
	}
	return plan, nil
}

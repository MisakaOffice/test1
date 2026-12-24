package baseline

import (
	"errors"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

type MigrationRequest struct {
	Source  VersionID
	Default Slot
}

type LegacyBackup struct {
	Catalog          Catalog `json:"catalog"`
	MigratedRevision uint64  `json:"migratedRevision"`
}

type ImportRequest struct {
	BaseDigest  [32]byte
	ImageDigest [32]byte
	Default     Slot
	AllowDropV1 bool
	Release     *imagerelease.History
}

func (catalog Catalog) migrationPlan(request MigrationRequest) (Plan, error) {
	if !catalog.IsLegacy() || catalog.Revision == ^uint64(0) {
		return Plan{}, errors.New("legacy catalog migration is not available")
	}
	if catalog.Draft != nil {
		return Plan{}, errors.New("resolve or explicitly discard the legacy draft before migrating")
	}
	if request.Default != V0 && request.Default != V1 {
		return Plan{}, errors.New("confirm which slot should be the default after migration")
	}
	plan := Plan{Action: Migrate, Source: request.Source, Default: request.Default}
	if len(catalog.Versions) == 1 {
		if request.Source != 0 || request.Default != V0 {
			return Plan{}, errors.New("only V0 is available in the legacy catalog")
		}
		return plan, nil
	}
	if request.Source == 0 || request.Source >= VersionID(len(catalog.Versions)) {
		return Plan{}, errors.New("explicitly confirm a published legacy generation to consolidate into V1")
	}
	if len(catalog.Versions) == 2 && catalog.Versions[1].Parent == 0 {
		plan.Version, plan.Reuse = request.Source, true
		return plan, nil
	}
	plan.Version = VersionID(len(catalog.Versions))
	return plan, nil
}

func (catalog Catalog) importPlan(request ImportRequest) (Plan, error) {
	if catalog.IsLegacy() {
		return Plan{}, ErrMigrationRequired
	}
	if catalog.Persistent() {
		return Plan{}, errors.New("请先处理不还原模式下的系统盘更改，再接收映像")
	}
	if catalog.Revision == ^uint64(0) || catalog.Draft != nil {
		return Plan{}, errors.New("cannot import while an update draft is registered or catalog revision is exhausted")
	}
	if request.Default != V0 && request.Default != V1 || request.ImageDigest == [32]byte{} && request.Default == V1 {
		return Plan{}, errors.New("invalid or absent default slot in image import")
	}
	if request.BaseDigest == [32]byte{} || catalog.Lineage() != request.BaseDigest {
		return Plan{}, errors.New("import requires the authenticated local V0; replacing a different V0 requires whole-system maintenance")
	}
	if request.ImageDigest == [32]byte{} && catalog.Published != 0 && !request.AllowDropV1 {
		return Plan{}, errors.New("explicit confirmation is required to remove the existing V1 slot")
	}
	if catalog.Published != 0 && len(catalog.Detached)+len(catalog.OldOrdinary)+len(catalog.RetiredDrafts) >= maxVersions {
		return Plan{}, errors.New("too many retained baseline files; verify and reclaim detached files before importing")
	}
	plan := Plan{Action: Import, BaseDigest: request.BaseDigest, ImageDigest: request.ImageDigest, Default: request.Default, AllowDropV1: request.AllowDropV1}
	if request.Release != nil {
		head, ok := request.Release.Latest()
		if !ok || request.ImageDigest == [32]byte{} {
			return Plan{}, errors.New("imported release history requires V1")
		}
		if err := matchRelease(*request.Release, head.SystemID, request.BaseDigest, request.ImageDigest); err != nil {
			return Plan{}, err
		}
		if catalog.Release != nil {
			local, _ := catalog.Release.Latest()
			if local.SystemID != head.SystemID {
				return Plan{}, errors.New("imported release belongs to a different system")
			}
		}
		plan.ReleaseID = head.ID
	}
	if request.ImageDigest != [32]byte{} {
		var err error
		plan.Version, err = catalog.nextGeneration()
		return plan, err
	}
	return plan, nil
}

func (catalog Catalog) migrationRollbackPlan() (Plan, error) {
	backup := catalog.LegacyBackup
	if catalog.IsLegacy() || backup == nil || catalog.Revision != backup.MigratedRevision || catalog.Revision == ^uint64(0) {
		return Plan{}, errors.New("migration rollback is only available before any post-migration changes")
	}
	_, reused := backup.Catalog.Lookup(catalog.Published)
	return Plan{Action: RollbackMigration, Version: backup.Catalog.Latest, Source: catalog.Published, Reuse: reused && catalog.Published != 0}, nil
}

func (catalog Catalog) SimpleMigration() (Plan, error) {
	if catalog.Pending != nil {
		return Plan{}, ErrPending
	}
	if !catalog.IsLegacy() || len(catalog.Versions) < 1 || len(catalog.Versions) > 2 {
		return Plan{}, errors.New("automatic migration requires V0 and at most one directly derived V1")
	}
	request := MigrationRequest{Default: V0}
	if len(catalog.Versions) == 2 {
		request.Source = 1
		if catalog.Latest == 1 {
			request.Default = V1
		}
	}
	return catalog.migrationPlan(request)
}

func (engine *Engine) PlanSimpleMigration() (Plan, error) {
	return engine.preview(Catalog.SimpleMigration)
}

func (engine *Engine) PrepareSimpleMigration() (Transaction, error) {
	return engine.prepare(Catalog.SimpleMigration)
}

func (engine *Engine) PlanMigration(request MigrationRequest) (Plan, error) {
	return engine.preview(func(catalog Catalog) (Plan, error) { return catalog.migrationPlan(request) })
}

func (engine *Engine) PlanImport(request ImportRequest) (Plan, error) {
	return engine.preview(func(catalog Catalog) (Plan, error) { return engine.importPlan(catalog, request) })
}

func (engine *Engine) PlanMigrationRollback() (Plan, error) {
	return engine.preview(Catalog.migrationRollbackPlan)
}

func (engine *Engine) PrepareMigration(request MigrationRequest) (Transaction, error) {
	return engine.prepare(func(catalog Catalog) (Plan, error) { return catalog.migrationPlan(request) })
}

func (engine *Engine) PrepareImport(request ImportRequest) (Transaction, error) {
	return engine.prepareRelease(func(catalog Catalog) (Plan, error) { return engine.importPlan(catalog, request) }, request.Release)
}

func (engine *Engine) importPlan(catalog Catalog, request ImportRequest) (Plan, error) {
	if request.Release != nil && engine.systemID != "" {
		if head, ok := request.Release.Latest(); !ok || head.SystemID != engine.systemID {
			return Plan{}, errors.New("imported release belongs to a different system")
		}
	}
	return catalog.importPlan(request)
}

func (engine *Engine) PrepareMigrationRollback() (Transaction, error) {
	return engine.prepare(Catalog.migrationRollbackPlan)
}

func (transaction Transaction) RollbackImageName() string {
	return "migration-image-" + transaction.ID + ".vhdx"
}

func (transaction Transaction) RollbackTemplateName() string {
	return "migration-blank-" + transaction.ID + ".vhdx"
}

func (catalog *Catalog) finishMigration(transaction Transaction, evidence Evidence) error {
	plan := transaction.Plan
	want := Evidence{}
	if catalog.Active != nil {
		want.ActiveFileID = catalog.Active.FileID
	}
	if plan.Version != 0 {
		if plan.Reuse {
			version := catalog.Versions[plan.Source]
			if evidence.Image != version.Image || evidence.Template != version.Template {
				return errors.New("simple migration requires exact existing V1 image and template evidence")
			}
		} else if !catalog.freshArtifacts(evidence) {
			return errors.New("migration requires fresh, verified V1 artifacts")
		}
		want.Image, want.Template = evidence.Image, evidence.Template
	}
	if evidence != want {
		return errors.New("migration must preserve the registered active layer")
	}
	prior := *catalog
	prior.Pending = nil
	prior.Versions = append([]Version(nil), catalog.Versions...)
	catalog.Format = format
	catalog.LegacyBackup = &LegacyBackup{Catalog: prior, MigratedRevision: catalog.Revision + 1}
	if prior.Active != nil {
		catalog.MigratedActiveID = prior.Active.FileID
	}
	catalog.Reclaim = nil
	catalog.Versions = []Version{prior.Versions[0]}
	catalog.LastGeneration = VersionID(len(prior.Versions) - 1)
	catalog.Latest = 0
	if plan.Version != 0 {
		catalog.installVersion(plan.Version, evidence)
		if plan.Default == V0 {
			catalog.Latest = 0
		}
	}
	return nil
}

func (catalog *Catalog) finishMigrationRollback(transaction Transaction, evidence Evidence) error {
	want := Evidence{}
	if catalog.Active != nil {
		want.ActiveFileID = catalog.Active.FileID
	}
	if catalog.Published != 0 {
		selected, _ := catalog.SlotVersion(V1)
		want.Image, want.Template = selected.Image, selected.Template
	}
	if evidence != want || transaction.Plan.Source != catalog.Published {
		return errors.New("migration rollback requires the exact active and archived migration file identities")
	}
	prior := catalog.LegacyBackup.Catalog
	prior.Revision = catalog.Revision
	*catalog = prior
	return nil
}

func (catalog *Catalog) finishImport(transaction Transaction, evidence Evidence) error {
	plan := transaction.Plan
	want := Evidence{}
	if catalog.Active != nil {
		want.ActiveFileID = catalog.Active.FileID
	}
	if plan.Version != 0 {
		if !catalog.freshArtifacts(evidence) || evidence.Image.ContentDigest != plan.ImageDigest {
			return errors.New("imported V1 does not match the previewed digest or fresh local file identities")
		}
		want.Image, want.Template = evidence.Image, evidence.Template
	}
	if evidence != want {
		return errors.New("import did not preserve the existing active layer")
	}
	catalog.withdrawVersion()
	catalog.Release = catalog.PendingRelease
	if plan.Version != 0 {
		catalog.installVersion(plan.Version, evidence)
		if plan.Default == V0 {
			catalog.Latest = 0
		}
	}
	return nil
}

func (catalog Catalog) freshArtifacts(evidence Evidence) bool {
	seen, _ := catalog.identities()
	if catalog.IsLegacy() {
		seen, _ = catalog.legacyIdentities()
	}
	return evidence.Image.valid() && evidence.Template.valid() && evidence.Image.FileID != evidence.Template.FileID &&
		!seen[evidence.Image.FileID] && !seen[evidence.Template.FileID]
}

func (catalog *Catalog) withdrawVersion() {
	if catalog.Published != 0 {
		catalog.Detached = append(catalog.Detached, catalog.Versions[1])
		catalog.Versions = catalog.Versions[:1]
	}
	catalog.Published, catalog.Latest = 0, 0
}

func (catalog *Catalog) installVersion(id VersionID, evidence Evidence) {
	catalog.Versions = append(catalog.Versions, Version{ID: id, Image: evidence.Image, Template: evidence.Template})
	catalog.Published, catalog.Latest, catalog.LastGeneration = id, id, id
}

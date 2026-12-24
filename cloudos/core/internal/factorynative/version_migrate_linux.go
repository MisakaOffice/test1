package factorynative

import (
	"context"
	"errors"
	"fmt"

	"clouddesktop/cloudos/core/internal/baseline"
)

func (store versionStorage) migrate(ctx context.Context, engine *baseline.Engine, catalog baseline.Catalog, rollback bool) error {
	if !rollback && !catalog.IsLegacy() {
		return store.verifyVersionLayout(ctx, catalog, true)
	}
	before := catalog
	preview, prepare := engine.PlanSimpleMigration, engine.PrepareSimpleMigration
	if rollback {
		preview, prepare = engine.PlanMigrationRollback, engine.PrepareMigrationRollback
	}
	plan, err := preview()
	if err != nil {
		return err
	}
	if rollback {
		if plan.Source != 0 && !plan.Reuse {
			return errors.New("a consolidated migration requires offline archival before rollback")
		}
		before = catalog.LegacyBackup.Catalog
	}
	evidence, err := store.migrationEvidence(ctx, before, plan)
	if err != nil {
		return err
	}
	if err := store.host.recheck(ctx, store.state); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	transaction, err := prepare()
	if err != nil {
		return err
	}
	if transaction.Plan != plan {
		return baseline.ErrStale
	}
	return engine.Commit(transaction, evidence)
}

func (store versionStorage) migrationEvidence(ctx context.Context, old baseline.Catalog, plan baseline.Plan) (baseline.Evidence, error) {
	var evidence baseline.Evidence
	if !old.IsLegacy() || old.Draft != nil || len(old.Versions) > 2 {
		return evidence, errors.New("legacy drafts and multi-generation or branched histories require explicit offline maintenance; no disks were changed")
	}
	source := plan.Source
	if source != 0 {
		version, ok := old.Lookup(source)
		if !ok || !plan.Reuse || version.Parent != 0 {
			return evidence, errors.New("simple migration must reuse the verified V0 child")
		}
		evidence.Image, evidence.Template = version.Image, version.Template
	}
	if old.Active != nil {
		evidence.ActiveFileID = old.Active.FileID
	}
	if err := store.verifyVersionLayout(ctx, old, true); err != nil {
		return baseline.Evidence{}, fmt.Errorf("legacy layout was not verified: %w", err)
	}
	return evidence, nil
}

func (store versionStorage) verifyVersionLayout(ctx context.Context, catalog baseline.Catalog, fullNTFS bool) error {
	check := newVersionPreflight()
	observePath := func(path []baseline.Version) error {
		for _, version := range path {
			if err := store.observe(ctx, check, version.ID.ImageName(), version.Image.FileID); err != nil {
				return err
			}
		}
		return nil
	}
	type chain struct {
		path []baseline.Version
		leaf string
	}
	var chains []chain
	for _, version := range catalog.Versions {
		path, err := versionAncestry(catalog, version.ID)
		if err != nil {
			return err
		}
		if err := observePath(path); err != nil {
			return err
		}
		leaf := version.ID.TemplateName()
		if err := store.observe(ctx, check, leaf, version.Template.FileID); err != nil {
			return err
		}
		chains = append(chains, chain{path, leaf})
	}
	addWorking := func(name, id string, parent baseline.VersionID) error {
		path, err := versionAncestry(catalog, parent)
		if err != nil {
			return err
		}
		if err := observePath(path); err != nil {
			return err
		}
		if err := store.observe(ctx, check, name, id); err != nil {
			return err
		}
		chains = append(chains, chain{path, name})
		return nil
	}
	if active := catalog.Active; active != nil {
		if err := addWorking(activeName, active.FileID, active.Parent); err != nil {
			return err
		}
	}
	if leaf := catalog.DraftPath(); leaf != "" && leaf != activeName {
		if err := addWorking(leaf, catalog.Draft.FileID, catalog.Draft.Parent); err != nil {
			return err
		}
	}
	if catalog.IsLegacy() && catalog.Reclaim != nil {
		if err := store.observe(ctx, check, catalog.Reclaim.Name(), catalog.Reclaim.FileID); err != nil {
			return err
		}
	}
	if err := store.mount(ctx, false, fullNTFS, func(mount versionMount) error {
		if catalog.Active == nil {
			if err := absentVersionFile(mount.boot, activeName); err != nil {
				return err
			}
		}
		for _, item := range chains {
			top := item.path[len(item.path)-1]
			published := item.leaf == top.ID.TemplateName()
			if !fullNTFS && item.leaf == activeName && catalog.Active != nil && catalog.Active.Role == baseline.NormalRole && catalog.DraftPath() != activeName {
				if err := store.checkChainOrDisposableNormal(ctx, mount, check, item.path, item.leaf, item.leaf, false, false, false); err != nil {
					return err
				}
				continue
			}
			if err := store.checkChain(ctx, mount, check, item.path, item.leaf, item.leaf, published && top.ID == catalog.Latest, fullNTFS, false); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return store.confirmReferences(ctx, check)
}

func confirmVersionContent(ctx context.Context, mount versionMount, check versionPreflight, version baseline.Version) error {
	object, err := check.open(mount, version.ID.ImageName())
	if err != nil {
		return err
	}
	return errors.Join(verifyDigest(ctx, object.file, object.info.Size(), version.Image.ContentDigest), object.stable(mount), object.file.Close())
}

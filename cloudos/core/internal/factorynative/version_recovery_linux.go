package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
)

func (store versionStorage) recoverVersion(ctx context.Context, root *os.Root, engine *baseline.Engine, catalog baseline.Catalog) error {
	tx := *catalog.Pending
	switch tx.Plan.Action {
	case baseline.CompactBase, baseline.RollbackCompactBase:
		return store.recoverCompactBase(ctx, root, engine, catalog)
	case baseline.Migrate, baseline.RollbackMigration:
		old := catalog
		if tx.Plan.Action == baseline.RollbackMigration {
			old = catalog.LegacyBackup.Catalog
		}
		evidence, err := store.migrationEvidence(ctx, old, tx.Plan)
		if err != nil {
			return errors.Join(baseline.ErrPending, err)
		}
		if err := store.host.recheck(ctx, store.state); err != nil {
			return err
		}
		return engine.Commit(tx, evidence)
	case baseline.Import:
		return recoverPortableImport(ctx, store, engine, catalog)
	}
	if catalog.IsLegacy() {
		return errors.Join(baseline.ErrPending, errors.New("preserve all legacy disks and recover the old transaction offline before migrating"))
	}
	return engine.Abort(tx, func(saved baseline.Catalog, pending baseline.Transaction) error {
		if saved.Revision != catalog.Revision || pending != tx {
			return baseline.ErrStale
		}
		if err := store.restoreWorkingFiles(ctx, saved, tx); err != nil {
			return err
		}
		if err := store.verifyVersionLayout(ctx, saved, true); err != nil {
			return err
		}
		return store.host.recheck(ctx, store.state)
	})
}

func (store versionStorage) restoreWorkingFiles(ctx context.Context, catalog baseline.Catalog, tx baseline.Transaction) error {
	names := []string{activeName, tx.RetiredName()}
	if catalog.Draft != nil {
		names = append(names, catalog.Draft.Name())
	}
	check := newVersionPreflight()
	files := make(map[string]string, len(names)+1)
	err := store.mount(ctx, false, false, func(mount versionMount) error {
		for _, name := range names {
			present, err := presentVersionFile(mount.boot, name)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			object, err := check.open(mount, name)
			if err != nil {
				return err
			}
			if err := errors.Join(object.stable(mount), object.file.Close()); err != nil {
				return err
			}
		}
		if present, err := presentVersionFile(mount.boot, tx.StageName()); err != nil {
			return err
		} else if present {
			files[tx.StageName()] = "occupied"
		}
		return nil
	})
	if err != nil {
		return err
	}
	for name, stat := range check.seen {
		ref, err := store.reference(ctx, name, stat.Sys().(*syscall.Stat_t).Ino)
		if err != nil {
			return err
		}
		files[name], check.refs[name] = versionFileID(ref), ref
	}
	moves, err := planVersionRecovery(catalog, files)
	if err != nil || len(moves) == 0 {
		return err
	}
	moved := newVersionPreflight()
	if err := store.mount(ctx, true, false, func(mount versionMount) error {
		for _, move := range moves {
			object, err := check.open(mount, move.from)
			if err != nil {
				return err
			}
			if move.newChild {
				parent, ok := catalog.Lookup(tx.Plan.Parent)
				if !ok || object.info.Size() > maxTemplate {
					return errors.Join(errors.New("unregistered active file is not the prepared empty working layer"), object.file.Close())
				}
				if err := verifyDigest(ctx, object.file, object.info.Size(), parent.Template.ContentDigest); err != nil {
					return errors.Join(fmt.Errorf("cannot identify unregistered active as the prepared empty child: %w", err), object.file.Close())
				}
			}
			if err := errors.Join(moveVersionFile(mount.boot, move.from, move.to, object.info), object.file.Close()); err != nil {
				return err
			}
			moved.refs[move.to] = check.refs[move.from]
		}
		return nil
	}); err != nil {
		return err
	}
	return store.confirmReferences(ctx, moved)
}

func presentVersionFile(root *os.Root, name string) (bool, error) {
	_, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, absentVersionFile(root, name)
	}
	return err == nil, err
}

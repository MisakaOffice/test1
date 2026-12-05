package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"clouddesktop/guestool/internal/baseline"
)

var errBaselineUninitialized = errors.New("baseline catalog not initialized; explicit root baseline-init required")

func checkVersionMarkers(catalogErr, keyErr error, initialize bool) error {
	if initialize {
		if !errors.Is(catalogErr, fs.ErrNotExist) || !errors.Is(keyErr, fs.ErrNotExist) {
			return maintenanceError(errors.New("baseline catalog or key exists or cannot be checked; refusing reinitialization"))
		}
		return nil
	}
	if errors.Is(catalogErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist) {
		return errBaselineUninitialized
	}
	if catalogErr != nil || keyErr != nil {
		return maintenanceError(fmt.Errorf("baseline catalog and key must both exist and be accessible: %w", errors.Join(catalogErr, keyErr)))
	}
	return nil
}

func legacyVersionGuard(disk diskTarget) error {
	root, err := openSealDir(disk, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{baseline.CatalogName, versionKeyName} {
		if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			return maintenanceError(errors.New("baseline catalog or key exists or cannot be checked; legacy mutation is disabled"))
		}
	}
	return nil
}

func RunVersion(ctx context.Context, verb string) (VersionResult, error) {
	if !ValidVersionVerb(verb) {
		return VersionResult{}, errors.New("unknown baseline command")
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return VersionResult{}, errors.New("baseline operations require root")
	}
	registered, err := loadProfile()
	if err != nil {
		return VersionResult{}, fmt.Errorf("%s: %w", profilePath, err)
	}
	host := linuxHost{registered: registered}
	return withNativeLock(registered, func() (VersionResult, error) { return host.runVersion(ctx, verb) })
}

func (host linuxHost) runVersion(ctx context.Context, verb string) (_ VersionResult, resultErr error) {
	if err := requireNoBlankIntent(); err != nil {
		return VersionResult{}, err
	}
	state, err := host.identify(ctx)
	if err != nil {
		return VersionResult{}, err
	}
	init := verb == "baseline-init"
	root, err := openSealDir(state.disk, false)
	if errors.Is(err, fs.ErrNotExist) && !init {
		return VersionResult{}, errBaselineUninitialized
	}
	if err != nil {
		return VersionResult{}, maintenanceError(err)
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	_, markerErr := root.Lstat(baseline.CatalogName)
	_, keyErr := root.Lstat(versionKeyName)
	if err := checkVersionMarkers(markerErr, keyErr, init); err != nil {
		return VersionResult{}, err
	}
	seal, generation, err := readSeal(root)
	if err != nil {
		return VersionResult{}, maintenanceError(err)
	}
	if err := seal.checkDeployment(host.registered, state.disk); err != nil {
		return VersionResult{}, err
	}
	openEngine := func() (*baseline.Engine, error) {
		key, err := versionCatalogKey(root, init)
		if err != nil {
			return nil, err
		}
		return baseline.Open(root, baseline.Binding{Installation: seal.Machine + ":" + seal.Disk, SealGeneration: generation}, key, host.registered.systemID)
	}
	store := versionStorage{host, state, seal}
	result := VersionResult{SchemaVersion: VersionReceiptSchema, SystemID: host.registered.systemID, Action: verb, Verification: "authenticated-catalog"}
	var engine *baseline.Engine
	if init {
		if err := host.inspectESP(ctx, state); err != nil {
			return VersionResult{}, err
		}
		if err := store.initialize(ctx, func(base, blank baseline.Artifact, legacy string) error {
			var err error
			engine, err = openEngine()
			if err != nil {
				return err
			}
			return engine.Initialize(base, blank, legacy)
		}); err != nil {
			return VersionResult{}, maintenanceError(err)
		}
		result.Verification = "offline-chain"
	} else {
		engine, err = openEngine()
		if err != nil {
			return VersionResult{}, maintenanceError(err)
		}
	}
	catalog, err := engine.Load()
	if err != nil {
		return VersionResult{}, maintenanceError(err)
	}
	if catalog.Pending != nil && verb != "baseline-recover" {
		return VersionResult{}, maintenanceError(fmt.Errorf("%w (%s, %s); use root baseline-recover; do not remove or overwrite the referenced disks", baseline.ErrPending, catalog.Pending.Plan.Action, catalog.Pending.ID))
	}
	if catalog.IsLegacy() && verb != "baseline-migrate" && verb != "baseline-recover" {
		return VersionResult{}, maintenanceError(fmt.Errorf("%w: run root baseline-migrate; do not reinitialize or discard a legacy draft", baseline.ErrMigrationRequired))
	}
	if !init && verb != "baseline-status" {
		if err := host.recheck(ctx, state); err != nil {
			return VersionResult{}, err
		}
		if err := host.inspectESP(ctx, state); err != nil {
			return VersionResult{}, fmt.Errorf("ESP verification: %w", err)
		}
		action, boots := versionAction(verb)
		switch verb {
		case "baseline-migrate", "baseline-migrate-rollback":
			err = store.migrate(ctx, engine, catalog, verb == "baseline-migrate-rollback")
			result.Verification = "offline-chain"
		case "baseline-recover":
			if catalog.Pending == nil {
				err = errors.New("no pending baseline transaction")
			} else {
				err = store.recoverVersion(ctx, engine, catalog)
			}
			result.Verification = "offline-chain"
		case "baseline-reclaim":
			_, err = store.reclaim(ctx, engine, catalog)
			result.Verification = "sealed-metadata"
		default:
			err = store.apply(ctx, engine, catalog, action)
			result.Verification = "sealed-metadata"
			if action == baseline.Publish {
				result.Verification = "offline-chain"
			}
		}
		if err != nil {
			return VersionResult{}, maintenanceError(err)
		}
		catalog, err = engine.Load()
		if err != nil || catalog.Pending != nil {
			return VersionResult{}, maintenanceError(errors.Join(errors.New("cannot confirm committed catalog"), err))
		}
		if action == baseline.Publish || action == baseline.Normal && catalog.Reclaim != nil {
			var reclaimErr error
			if action == baseline.Publish {
				_, reclaimErr = store.reclaim(ctx, engine, catalog)
			} else {
				reclaimErr = store.reclaimOrdinaryAfterStart(ctx, engine, catalog)
			}
			catalog, err = confirmVersionRetention(engine, catalog, &result, reclaimErr)
			if err != nil {
				return VersionResult{}, maintenanceError(err)
			}
		}
		if boots {
			if catalog.Active == nil || catalog.Active.Parent != catalog.Latest && action == baseline.Normal ||
				action != baseline.Normal && (catalog.Active.Role != baseline.DraftRole || catalog.Active.Parent != catalog.Published) {
				return VersionResult{}, maintenanceError(errors.New("committed working layer does not match the requested boot slot"))
			}
			if err := host.schedule(ctx, state); err != nil {
				return VersionResult{}, fmt.Errorf("catalog committed; firmware handoff unconfirmed: %w", err)
			}
			result.BootNext = fmt.Sprintf("%04X", state.windowsBoot)
			result.BootSlot = string(baseline.V0)
			if catalog.Active.Parent != 0 {
				result.BootSlot = string(baseline.V1)
			}
		}
	}
	result.Version = string(catalog.LatestSlot())
	result.Draft = catalog.Draft != nil
	result.PublishedGeneration = uint64(catalog.Published)
	if head, ok := catalog.ReleaseHistory().Latest(); ok {
		result.PublishedRevision, result.PublishedReleaseID = head.Revision, head.ID
	}
	if catalog.IsLegacy() {
		result.Version = fmt.Sprintf("V%d", catalog.Latest)
		result.PublishedGeneration = uint64(len(catalog.Versions) - 1)
	}
	if result.PublishedGeneration != 0 {
		result.Previous = string(baseline.V0)
		if catalog.Latest == 0 {
			result.Previous = string(baseline.V1)
		}
	}
	return result, nil
}

func versionAction(verb string) (baseline.Action, bool) {
	switch verb {
	case "baseline-start":
		return baseline.Normal, true
	case "baseline-update":
		return baseline.StartUpdate, true
	case "baseline-resume":
		return baseline.Resume, true
	case "baseline-publish":
		return baseline.Publish, false
	case "baseline-discard":
		return baseline.Discard, false
	case "baseline-rollback":
		return baseline.RollbackPrevious, false
	default:
		return "", false
	}
}

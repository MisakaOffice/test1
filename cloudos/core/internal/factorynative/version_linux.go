package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"clouddesktop/cloudos/core/internal/baseline"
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
	return withNativeLock(ctx, registered, func() (VersionResult, error) { return host.runVersion(ctx, verb) })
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
	compactPending := false
	if verb == "baseline-recover" {
		if action, ok := baseline.PeekPendingAction(root); ok && isCompactAction(action) {
			compactPending = true
		}
	}
	sealMissing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !(compactPending && sealMissing) {
		return VersionResult{}, maintenanceError(err)
	}
	rebinding := compactPending && sealMissing
	if !sealMissing {
		if err := seal.checkDeployment(host.registered, state.disk); err != nil {
			if !compactPending {
				return VersionResult{}, err
			}
			rebinding = true
		}
	}
	if rebinding {
		seal = newSeal(host.registered, state.disk)
		seal.CacheSerial, err = readCacheSerial(state.disk.parts[3])
		if err != nil {
			return VersionResult{}, maintenanceError(err)
		}
	}
	store := versionStorage{host: host, state: state, seal: seal}
	openEngine := func() (*baseline.Engine, error) {
		key, err := versionCatalogKey(root, init)
		if err != nil {
			return nil, err
		}
		if compactPending {
			engine, _, err := baseline.OpenRebinding(root, seal.Machine+":"+seal.Disk, key, host.registered.systemID)
			return engine, err
		}
		if _, boots := versionAction(verb); boots {
			store.verified = &versionVerifyCache{root, key, generation}
		}
		return baseline.Open(root, baseline.Binding{Installation: seal.Machine + ":" + seal.Disk, SealGeneration: generation}, key, host.registered.systemID)
	}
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
	if compactPending && (catalog.Pending == nil || !isCompactAction(catalog.Pending.Plan.Action)) {
		return VersionResult{}, maintenanceError(baseline.ErrStale)
	}
	if catalog.Pending != nil && verb != "baseline-recover" {
		return VersionResult{}, maintenanceError(fmt.Errorf("%w (%s, %s); use root baseline-recover; do not remove or overwrite the referenced disks", baseline.ErrPending, catalog.Pending.Plan.Action, catalog.Pending.ID))
	}
	if catalog.IsLegacy() && verb != "baseline-migrate" && verb != "baseline-recover" {
		return VersionResult{}, maintenanceError(fmt.Errorf("%w: run root baseline-migrate; do not reinitialize or discard a legacy draft", baseline.ErrMigrationRequired))
	}
	mutating := !init && verb != "baseline-status" && verb != "baseline-boot-status"
	if mutating {
		if err := host.recheck(ctx, state); err != nil {
			return VersionResult{}, err
		}
		if err := host.inspectESP(ctx, state); err != nil {
			return VersionResult{}, fmt.Errorf("ESP verification: %w", err)
		}
	}
	if verb == "baseline-repair" {
		if err := store.repair(ctx, catalog, &result); err != nil {
			return VersionResult{}, err
		}
	} else if mutating {
		action, boots := versionAction(verb)
		switch verb {
		case "baseline-migrate", "baseline-migrate-rollback":
			err = store.migrate(ctx, engine, catalog, verb == "baseline-migrate-rollback")
			result.Verification = "offline-chain"
		case "baseline-recover":
			if catalog.Pending == nil {
				if previous := catalog.PreviousBase; previous != nil && catalog.Versions[0].Image.ContentDigest == host.registered.base {
					err = store.rebindBasePolicies(root, previous.Image.ContentDigest, host.registered.base)
				} else {
					err = errors.New("no pending baseline transaction")
				}
			} else {
				err = store.recoverVersion(ctx, root, engine, catalog)
			}
			result.Verification = "offline-chain"
		case "baseline-compact-base":
			result.CompactedBytes, err = store.compactBase(ctx, root, engine, catalog)
			result.Verification = "offline-chain"
		case "baseline-compact-base-rollback":
			err = store.compactBaseRollback(ctx, root, engine, catalog)
			result.Verification = "offline-chain"
		case "baseline-reclaim":
			_, err = store.reclaim(ctx, engine, catalog, true)
			result.Verification = "sealed-metadata"
		case "baseline-reclaim-orphans":
			var beforeFree uint64
			if sum, sErr := store.storageSummary(ctx, catalog); sErr == nil && sum != nil {
				beforeFree = sum.CacheFreeBytes
			}
			_, _ = store.reclaim(ctx, engine, catalog, false)
			if loaded, lErr := engine.Load(); lErr == nil {
				catalog = loaded
			}
			err = store.reclaimOrphans(ctx, catalog, &result)
			if err == nil && beforeFree > 0 {
				if sumAfter, sErr := store.storageSummary(ctx, catalog); sErr == nil && sumAfter != nil && sumAfter.CacheFreeBytes > beforeFree && sumAfter.CacheFreeBytes-beforeFree > result.ReclaimedBytes {
					result.ReclaimedBytes = sumAfter.CacheFreeBytes - beforeFree
				}
			}
			result.Verification = "sealed-metadata"
		default:
			var preReclaimErr error
			if boots {
				_, preReclaimErr = store.reclaim(ctx, engine, catalog, false)
				if loaded, lErr := engine.Load(); lErr == nil {
					catalog = loaded
				}
				if catalog.Draft == nil && !catalog.Persistent() {
					var orphanRes VersionResult
					preReclaimErr = errors.Join(preReclaimErr, store.reclaimOrphans(ctx, catalog, &orphanRes))
				}
			}
			err = store.apply(ctx, engine, catalog, action)
			if err != nil && preReclaimErr != nil {
				err = fmt.Errorf("%w (pre-reclaim: %v)", err, preReclaimErr)
			}
			result.Verification = "sealed-metadata"
			if action.Publishes() {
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
		if action.Publishes() || boots {
			_, reclaimErr := store.reclaim(ctx, engine, catalog, action.Publishes())
			catalog, err = confirmVersionRetention(engine, catalog, &result, reclaimErr)
			if err != nil {
				return VersionResult{}, maintenanceError(err)
			}
		}
		if boots {
			role, parent := baseline.NormalRole, catalog.Latest
			switch action {
			case baseline.StartPersistent, baseline.ResumePersistent:
				role = baseline.PersistentRole
			case baseline.StartUpdate, baseline.Resume:
				role, parent = baseline.DraftRole, catalog.Published
			}
			if catalog.Active == nil || catalog.Active.Role != role || catalog.Active.Parent != parent {
				return VersionResult{}, maintenanceError(errors.New("committed working layer does not match the requested boot slot"))
			}
			entry := state.windowsBoot
			if factoryEFIHash != "" && directEligible(verb, catalog) {
				entry, err = store.scheduleDirect(ctx, catalog)
			} else {
				err = host.schedule(ctx, state)
			}
			if err != nil {
				return VersionResult{}, fmt.Errorf("catalog committed; firmware handoff unconfirmed: %w", err)
			}
			result.BootNext = fmt.Sprintf("%04X", entry)
			result.BootSlot = string(baseline.V0)
			if catalog.Active.Parent != 0 {
				result.BootSlot = string(baseline.V1)
			}
		}
	}
	result.Version = string(catalog.LatestSlot())
	if verb == "baseline-status" {
		summary, storageErr := store.storageSummary(ctx, catalog)
		result.Storage = summary
		if storageErr != nil {
			result.StorageWarning = fmt.Sprintf("%.300s", storageErr.Error())
		}
	}
	result.Draft = catalog.Draft != nil
	result.Persistent = catalog.Persistent()
	result.PublishedGeneration = uint64(catalog.Published)
	if head, ok := catalog.ReleaseHistory().Latest(); ok {
		result.PublishedRevision, result.PublishedReleaseID = head.Revision, head.ID
		if verb == "baseline-status" {
			result.LineageID, result.V0SHA256, result.ContentSHA256 = head.LineageID, head.V0Digest, head.V1Digest
			if result.Version == "V0" {
				result.ContentSHA256 = head.V0Digest
			}
		}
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
	case "baseline-persist":
		return baseline.StartPersistent, true
	case "baseline-persist-resume":
		return baseline.ResumePersistent, true
	case "baseline-persist-publish":
		return baseline.PublishPersistent, false
	case "baseline-persist-discard":
		return baseline.DiscardPersistent, false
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

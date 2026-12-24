package baseline

import (
	"encoding/hex"
	"errors"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

func (catalog Catalog) ReleaseHistory() imagerelease.History {
	if catalog.Release == nil {
		return imagerelease.History{}
	}
	return catalog.Release.Clone()
}

func cloneRelease(release *imagerelease.History) *imagerelease.History {
	if release == nil {
		return nil
	}
	copy := release.Clone()
	return &copy
}

func matchRelease(release imagerelease.History, systemID string, baseDigest, imageDigest [32]byte) error {
	return release.Match(systemID, hex.EncodeToString(baseDigest[:]), hex.EncodeToString(imageDigest[:]))
}

func (catalog Catalog) matchesSystem(systemID string) bool {
	for _, release := range []*imagerelease.History{catalog.Release, catalog.PendingRelease} {
		if release != nil {
			if head, ok := release.Latest(); !ok || head.SystemID != systemID {
				return false
			}
		}
	}
	return catalog.Pending == nil || catalog.Pending.Plan.SystemID == "" || catalog.Pending.Plan.SystemID == systemID
}

func (engine *Engine) actionPlan(catalog Catalog, action Action) (Plan, error) {
	plan, err := catalog.plan(action)
	if err == nil && action.Publishes() {
		plan.SystemID = engine.systemID
		if catalog.Release != nil {
			head, _ := catalog.Release.Latest()
			plan.SystemID = head.SystemID
		}
	}
	return plan, err
}

func (catalog *Catalog) appendRelease(transaction Transaction, systemID string, imageDigest [32]byte) error {
	if transaction.Plan.SystemID != "" {
		systemID = transaction.Plan.SystemID
	}
	image := hex.EncodeToString(imageDigest[:])
	var release imagerelease.History
	var err error
	if catalog.Release != nil {
		release, err = catalog.Release.Append(image)
	} else if systemID != "" {
		base := catalog.Lineage()
		release, err = imagerelease.New(systemID, hex.EncodeToString(base[:]), transaction.ID, image)
	} else {
		return nil
	}
	if err != nil {
		return err
	}
	catalog.Release = &release
	return nil
}

// RegisterRelease adopts release history for the published V1. baseDigest is
// the V0 lineage (Catalog.Lineage()), not necessarily the V0 file digest; the
// caller verifies the V0 file against Versions[0].Image.ContentDigest first.
func (engine *Engine) RegisterRelease(systemID string, baseDigest, imageDigest [32]byte, source *imagerelease.History) error {
	if !imagerelease.ValidSystemID(systemID) || engine.systemID != "" && systemID != engine.systemID {
		return errors.New("invalid system identity for release registration")
	}
	catalog, err := engine.Load()
	if err != nil {
		return err
	}
	if catalog.Pending != nil {
		return ErrPending
	}
	if catalog.IsLegacy() {
		return ErrMigrationRequired
	}
	current, ok := catalog.SlotVersion(V1)
	if !ok || catalog.Lineage() != baseDigest || current.Image.ContentDigest != imageDigest {
		return errors.New("release registration requires exact verified V0 and V1 digests")
	}
	if catalog.Release != nil {
		if source != nil && catalog.matchesSystem(systemID) && catalog.Release.Equal(*source) {
			return nil
		}
		return errors.New("V1 already has a registered release")
	}
	if catalog.Revision == ^uint64(0) {
		return errors.New("baseline revision limit reached")
	}
	if source != nil {
		if err := matchRelease(*source, systemID, baseDigest, imageDigest); err != nil {
			return err
		}
		catalog.Release = cloneRelease(source)
	} else {
		lineage, err := randomID()
		if err != nil {
			return err
		}
		release, err := imagerelease.New(systemID, hex.EncodeToString(baseDigest[:]), lineage, hex.EncodeToString(imageDigest[:]))
		if err != nil {
			return err
		}
		catalog.Release = &release
	}
	catalog.Revision++
	return engine.save(catalog)
}

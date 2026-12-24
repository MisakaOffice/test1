package factorynative

import (
	"errors"
	"sort"
	"strings"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type orphanCandidate struct {
	name string
	size uint64
	info *vhdx.Info
}

func orphanCandidateName(name string) bool {
	return strings.HasPrefix(name, "retired-") && generatedWorkingFile.MatchString(name) || legacyRecoveryFile.MatchString(name)
}

func referencedVersionIdentities(catalog baseline.Catalog) map[string]bool {
	referenced := map[string]bool{}
	collectVersionIdentities(catalog, referenced, 0)
	delete(referenced, "")
	return referenced
}

func collectVersionIdentities(catalog baseline.Catalog, referenced map[string]bool, depth int) {
	for _, versions := range [][]baseline.Version{catalog.Versions, catalog.Detached} {
		for _, version := range versions {
			referenced[version.Image.FileID] = true
			referenced[version.Template.FileID] = true
		}
	}
	if catalog.Active != nil {
		referenced[catalog.Active.FileID] = true
	}
	if catalog.Draft != nil {
		referenced[catalog.Draft.FileID] = true
	}
	if catalog.Reclaim != nil {
		referenced[catalog.Reclaim.FileID] = true
	}
	for _, ordinary := range catalog.OldOrdinary {
		referenced[ordinary.FileID] = true
	}
	for _, retired := range catalog.RetiredDrafts {
		referenced[retired.Draft.FileID] = true
	}
	referenced[catalog.MigratedActiveID] = true
	if catalog.LegacyBackup != nil && depth < 4 {
		collectVersionIdentities(catalog.LegacyBackup.Catalog, referenced, depth+1)
	}
}

func filterOrphanNames(names []string, identity func(string) (string, error), referenced map[string]bool) (orphans, skipped []string) {
	for _, name := range names {
		if !orphanCandidateName(name) {
			continue
		}
		id, err := identity(name)
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		if referenced[id] {
			continue
		}
		orphans = append(orphans, name)
	}
	sort.Strings(orphans)
	sort.Strings(skipped)
	return orphans, skipped
}

func orphanDeletable(info *vhdx.Info, err error) error {
	if err != nil || info == nil {
		return errors.Join(errors.New("cannot parse the VHDX envelope"), err)
	}
	if info.HasPendingLog() {
		return errors.New("VHDX has an unreplayed log")
	}
	if !info.HasParent {
		return errors.New("VHDX has no parent and may be a base image")
	}
	return nil
}

func reclaimableCatalogNames(catalog baseline.Catalog) []string {
	var names []string
	for _, ordinary := range catalog.ReclaimableOrdinary() {
		names = append(names, ordinary.Name())
	}
	for _, draft := range catalog.ReclaimablePublishedDrafts() {
		names = append(names, draft.Name())
	}
	for _, draft := range catalog.ReclaimableDiscardedDrafts() {
		names = append(names, draft.Name())
	}
	for _, version := range catalog.ReclaimableVersions() {
		names = append(names, version.ID.ImageName(), version.ID.TemplateName())
	}
	return names
}

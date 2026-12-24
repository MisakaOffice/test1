package factorynative

import (
	"errors"
	"slices"
	"testing"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func orphanFixtureCatalog() baseline.Catalog {
	artifact := func(id string) baseline.Artifact { return baseline.Artifact{FileID: id} }
	legacy := baseline.Catalog{
		Versions: []baseline.Version{{ID: 0, Image: artifact("legacy-base"), Template: artifact("legacy-blank")}},
		Active:   &baseline.WorkingLayer{FileID: "legacy-active"},
		Reclaim:  &baseline.RetiredOrdinary{TxID: "00000000000000000000000000000001", FileID: "legacy-reclaim"},
	}
	return baseline.Catalog{
		Versions: []baseline.Version{
			{ID: 0, Image: artifact("base"), Template: artifact("blank")},
			{ID: 2, Parent: 0, Image: artifact("image-2"), Template: artifact("template-2")},
		},
		Detached:         []baseline.Version{{ID: 1, Image: artifact("image-1"), Template: artifact("template-1")}},
		Active:           &baseline.WorkingLayer{Role: baseline.NormalRole, Parent: 2, FileID: "active"},
		Draft:            &baseline.Draft{ID: "00000000000000000000000000000002", FileID: "draft"},
		Reclaim:          &baseline.RetiredOrdinary{TxID: "00000000000000000000000000000003", FileID: "reclaim"},
		OldOrdinary:      []baseline.RetiredOrdinary{{TxID: "00000000000000000000000000000004", FileID: "old-ordinary"}},
		RetiredDrafts:    []baseline.RetiredDraft{{Draft: baseline.Draft{ID: "00000000000000000000000000000005", FileID: "retired-draft"}}},
		LegacyBackup:     &baseline.LegacyBackup{Catalog: legacy},
		MigratedActiveID: "migrated-active",
	}
}

func TestReferencedVersionIdentitiesCoverEveryCatalogField(t *testing.T) {
	referenced := referencedVersionIdentities(orphanFixtureCatalog())
	want := []string{"base", "blank", "image-2", "template-2", "image-1", "template-1", "active", "draft", "reclaim", "old-ordinary", "retired-draft",
		"legacy-base", "legacy-blank", "legacy-active", "legacy-reclaim", "migrated-active"}
	for _, id := range want {
		if !referenced[id] {
			t.Fatalf("identity %s is not referenced", id)
		}
	}
	if len(referenced) != len(want) {
		t.Fatalf("referenced %d identities, want %d: %v", len(referenced), len(want), referenced)
	}
	if referenced[""] {
		t.Fatal("empty identity must never be referenced")
	}
	if plain := referencedVersionIdentities(baseline.Catalog{}); len(plain) != 0 {
		t.Fatalf("empty catalog references %v", plain)
	}
}

func TestOrphanCandidateNamesAreRetiredOrLegacyRecoveryFiles(t *testing.T) {
	for _, name := range []string{"retired-00112233445566778899aabbccddeeff.vhdx", "recovery-0f8fad5b-d9cb-469f-a165-70867728950e.vhdx"} {
		if !orphanCandidateName(name) {
			t.Fatalf("rejected %s", name)
		}
	}
	for _, name := range []string{"active.vhdx", "base.vhdx", "blank.vhdx", "version-1.vhdx", "blank-1.vhdx", "draft-00112233445566778899aabbccddeeff.vhdx",
		"stage-00112233445566778899aabbccddeeff.vhdx", "RETIRED-00112233445566778899AABBCCDDEEFF.VHDX", "recovery-0F8FAD5B-D9CB-469F-A165-70867728950E.vhdx",
		"recovery-0f8fad5bd9cb469fa16570867728950e.vhdx", "retired-0011.vhdx", "recovery-0f8fad5b-d9cb-469f-a165-70867728950e.vhdx.new", "../retired-00112233445566778899aabbccddeeff.vhdx"} {
		if orphanCandidateName(name) {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestOrphanFilterKeepsReferencedAndUnresolvedFiles(t *testing.T) {
	const referencedRetired = "retired-00000000000000000000000000000004.vhdx"
	const orphanRetired = "retired-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.vhdx"
	const orphanRecovery = "recovery-0f8fad5b-d9cb-469f-a165-70867728950e.vhdx"
	const unreadable = "recovery-11111111-2222-3333-4444-555555555555.vhdx"
	identities := map[string]string{
		referencedRetired: "old-ordinary",
		orphanRetired:     "00000000beef:0003",
		orphanRecovery:    "00000000cafe:0001",
		"active.vhdx":     "active",
	}
	var asked []string
	identity := func(name string) (string, error) {
		asked = append(asked, name)
		id, ok := identities[name]
		if !ok {
			return "", errors.New("ntfsinfo failed")
		}
		return id, nil
	}
	names := []string{"active.vhdx", "base.vhdx", orphanRecovery, unreadable, referencedRetired, orphanRetired, "version-2.vhdx"}
	orphans, skipped := filterOrphanNames(names, identity, referencedVersionIdentities(orphanFixtureCatalog()))
	if !slices.Equal(orphans, []string{orphanRecovery, orphanRetired}) {
		t.Fatalf("orphans = %v", orphans)
	}
	if !slices.Equal(skipped, []string{unreadable}) {
		t.Fatalf("skipped = %v", skipped)
	}
	if slices.Contains(asked, "active.vhdx") || slices.Contains(asked, "base.vhdx") || slices.Contains(asked, "version-2.vhdx") {
		t.Fatalf("resolved identities for non-candidates: %v", asked)
	}
}

func TestOrphanDeletableRequiresParsedChildWithoutPendingLog(t *testing.T) {
	guid, err := vhdx.NewGUID()
	if err != nil {
		t.Fatal(err)
	}
	if err := orphanDeletable(&vhdx.Info{HasParent: true}, nil); err != nil {
		t.Fatalf("rejected a clean child: %v", err)
	}
	for name, test := range map[string]struct {
		info *vhdx.Info
		err  error
	}{
		"parse failure": {&vhdx.Info{HasParent: true}, errors.New("truncated")},
		"nil info":      {nil, nil},
		"base-like":     {&vhdx.Info{HasParent: false}, nil},
		"pending log":   {&vhdx.Info{HasParent: true, LogGUID: guid}, nil},
	} {
		if orphanDeletable(test.info, test.err) == nil {
			t.Fatalf("%s: accepted for deletion", name)
		}
	}
}

func TestReclaimableCatalogNamesListEveryReclaimClass(t *testing.T) {
	catalog := orphanFixtureCatalog()
	catalog.Format = 2
	catalog.Draft = nil
	catalog.LegacyBackup = nil
	catalog.BootSequence = 5
	catalog.RetiredDrafts = append(catalog.RetiredDrafts, baseline.RetiredDraft{Draft: baseline.Draft{ID: "00000000000000000000000000000006", FileID: "published-draft"}, PublishedAs: 2})
	names := reclaimableCatalogNames(catalog)
	for _, want := range []string{catalog.Reclaim.Name(), catalog.OldOrdinary[0].Name()} {
		if !slices.Contains(names, want) {
			t.Fatalf("missing %s in %v", want, names)
		}
	}
	if len(catalog.ReclaimablePublishedDrafts()) != 0 && !slices.Contains(names, catalog.RetiredDrafts[1].Name()) {
		t.Fatalf("missing published draft in %v", names)
	}
	for _, name := range names {
		if !generatedWorkingFile.MatchString(name) && !generatedImmutableFile.MatchString(name) && name != "base.vhdx" && name != "blank.vhdx" {
			t.Fatalf("unsafe reclaim name %q", name)
		}
	}
}

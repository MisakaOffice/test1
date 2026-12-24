package systemcatalog

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func testCatalog(t *testing.T) (Catalog, string) {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "catalog")
	return Catalog{Dir: directory}, directory
}

func stageInstance(t *testing.T, catalog Catalog, files map[Role]string) Enrollment {
	t.Helper()
	stage, directory, err := catalog.CreateStaging()
	if err != nil {
		t.Fatal(err)
	}
	request := Enrollment{StagingID: stage, Name: "Classroom", OSType: "windows", Version: "10 LTSC", LineageID: "same-lineage"}
	for role, content := range files {
		name := string(role) + ".img"
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		request.Artifacts = append(request.Artifacts, Artifact{Role: role, Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))})
	}
	return request
}

func enrollInstance(t *testing.T, catalog Catalog, files map[Role]string) string {
	t.Helper()
	instance, err := catalog.Enroll(stageInstance(t, catalog, files))
	if err != nil {
		t.Fatal(err)
	}
	return instance.InstanceID
}

func TestEmptyListDoesNotCreateCatalog(t *testing.T) {
	catalog, directory := testCatalog(t)
	view, err := catalog.List()
	if err != nil || view.SchemaVersion != 1 || view.Systems == nil || len(view.Systems) != 0 || view.DefaultInstanceID != "" {
		t.Fatalf("empty catalog = %+v, %v", view, err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("list created catalog: %v", err)
	}
}

func TestSeparateBackingLeavesKeyInControlAndDeletesOnlySelectedInstance(t *testing.T) {
	parent := t.TempDir()
	catalog := Catalog{Dir: filepath.Join(parent, "control"), BackingDir: filepath.Join(parent, "pool")}
	first := enrollInstance(t, catalog, map[Role]string{RoleV0: "same content"})
	second := enrollInstance(t, catalog, map[Role]string{RoleV0: "same content"})
	if _, err := os.Stat(filepath.Join(catalog.BackingDir, keyFile)); !os.IsNotExist(err) {
		t.Fatal("catalog key exposed on image disk")
	}
	if _, err := os.Stat(filepath.Join(catalog.Dir, instanceDir(first), "v0.img")); !os.IsNotExist(err) {
		t.Fatal("image stored on control disk")
	}
	if err := catalog.Delete(first); err != nil {
		t.Fatal(err)
	}
	pools, err := os.ReadDir(filepath.Join(catalog.BackingDir, "CloudOS/Control/WindowsPools"))
	if err != nil || len(pools) != 1 || !validHex(pools[0].Name(), 16) {
		t.Fatal("expected private identified pool", err)
	}
	data, err := os.ReadFile(filepath.Join(catalog.BackingDir, "CloudOS/Systems", "Windows-"+second, "v0.img"))
	if err != nil || string(data) != "same content" {
		t.Fatalf("sibling changed: %q %v", data, err)
	}
	view, err := catalog.List()
	if err != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != second {
		t.Fatalf("unexpected list: %+v, %v", view, err)
	}
}

func TestStagingDoesNotInitializeAnUnrelatedDirectory(t *testing.T) {
	catalog, directory := testCatalog(t)
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "unrelated"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := catalog.CreateStaging(); err == nil {
		t.Fatal("unrelated directory accepted as catalog")
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 || entries[0].Name() != "unrelated" {
		t.Fatalf("initialization touched an unrelated directory: %v, %v", entries, err)
	}
}

func TestSameNameAndLineageUseIndependentIDs(t *testing.T) {
	catalog, directory := testCatalog(t)
	first := enrollInstance(t, catalog, map[Role]string{RoleV0: "same baseline"})
	second := enrollInstance(t, catalog, map[Role]string{RoleV0: "same baseline"})
	if first == second {
		t.Fatal("duplicate instance ID")
	}
	reopened := Catalog{Dir: directory}
	if err := reopened.Rename(first, "Exams"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.SetDefault(first); err != nil {
		t.Fatal(err)
	}
	view, err := catalog.List()
	if err != nil || view.DefaultInstanceID != first || len(view.Systems) != 2 {
		t.Fatalf("list = %+v, %v", view, err)
	}
	for _, system := range view.Systems {
		if system.Bootable || system.BootReason == "" {
			t.Fatalf("metadata-only system advertised a native boot: %+v", system)
		}
		if system.InstanceID == first && system.Name != "Exams" || system.InstanceID == second && system.Name != "Classroom" {
			t.Fatalf("rename reached wrong instance: %+v", system)
		}
	}
	if err := reopened.Delete(first); err != nil {
		t.Fatal(err)
	}
	view, err = catalog.List()
	if err != nil || view.DefaultInstanceID != "" || len(view.Systems) != 1 || view.Systems[0].InstanceID != second {
		t.Fatalf("after default deletion = %+v, %v", view, err)
	}
	if err := reopened.Delete(second); err != nil {
		t.Fatal(err)
	}
	view, err = catalog.List()
	if err != nil || view.DefaultInstanceID != "" || len(view.Systems) != 0 {
		t.Fatalf("after last deletion = %+v, %v", view, err)
	}
}

func TestEnrollRejectsUnverifiedBacking(t *testing.T) {
	catalog, directory := testCatalog(t)
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "original"})
	staged := filepath.Join(directory, "incoming", request.StagingID, request.Artifacts[0].Name)
	if err := os.WriteFile(staged, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Enroll(request); err == nil {
		t.Fatal("enrolled contents that do not match the expected digest")
	}
	view, err := catalog.List()
	if err != nil || len(view.Systems) != 0 {
		t.Fatalf("invalid stage became visible: %+v, %v", view, err)
	}
	if content, err := os.ReadFile(staged); err != nil || string(content) != "modified" {
		t.Fatalf("rejected enrollment touched the stage: %q, %v", content, err)
	}
}

func TestBusyDraftAndUnownedFilesPreventDeletion(t *testing.T) {
	catalog, directory := testCatalog(t)
	busy := enrollInstance(t, catalog, map[Role]string{RoleV0: "busy"})
	draft := enrollInstance(t, catalog, map[Role]string{RoleV0: "base", RoleDraft: "draft"})
	unowned := enrollInstance(t, catalog, map[Role]string{RoleV0: "base"})
	personal := filepath.Join(directory, "instances", unowned, "personal.img")
	if err := os.WriteFile(personal, []byte("personal"), 0600); err != nil {
		t.Fatal(err)
	}
	token, err := catalog.BeginActivity(busy, ActivityPendingBoot)
	if err != nil {
		t.Fatal(err)
	}
	reopened := Catalog{Dir: directory}
	if !errors.Is(reopened.Delete(busy), ErrBusy) || reopened.EndActivity(busy, "incorrect-token") == nil {
		t.Fatal("pending boot did not protect the instance")
	}
	if !errors.Is(reopened.Delete(draft), ErrDraft) || !errors.Is(reopened.Delete(unowned), ErrOwnership) {
		t.Fatal("draft or unowned file did not protect the instance")
	}
	if content, err := os.ReadFile(personal); err != nil || string(content) != "personal" {
		t.Fatalf("personal file changed: %q, %v", content, err)
	}
	if err := reopened.EndActivity(busy, token); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Delete(busy); err != nil {
		t.Fatal(err)
	}
}

func TestAlteredBackingIsNotDeleted(t *testing.T) {
	catalog, directory := testCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "original"})
	backing := filepath.Join(directory, "instances", id, "v0.img")
	if err := os.WriteFile(backing, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(catalog.Delete(id), ErrOwnership) {
		t.Fatal("altered backing was not protected")
	}
	if content, err := os.ReadFile(backing); err != nil || string(content) != "modified" {
		t.Fatalf("altered backing touched: %q, %v", content, err)
	}
}

func TestReplacementWithMatchingContentsIsNotOwned(t *testing.T) {
	catalog, directory := testCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "original"})
	backing := filepath.Join(directory, "instances", id, "v0.img")
	info, err := os.Stat(backing)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backing, filepath.Join(filepath.Dir(directory), "original.img")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backing, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(backing, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(catalog.Delete(id), ErrOwnership) {
		t.Fatal("replacement with identical contents was treated as the owned file")
	}
}

func TestDeclaredSharedBackingCannotBeDeletedWhileReferenced(t *testing.T) {
	catalog, directory := testCatalog(t)
	parent := enrollInstance(t, catalog, map[Role]string{RoleV0: "shared backing"})
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "owned backing", RoleActive: "active with logical reference"})
	request.DependsOn = []string{parent}
	child, err := catalog.Enroll(request)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(catalog.Delete(parent), ErrReferenced) {
		t.Fatal("deletion accepted referenced backing")
	}
	if err := catalog.Delete(child.InstanceID); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(directory, instanceDir(parent), "v0.img")); err != nil || string(content) != "shared backing" {
		t.Fatalf("deleting a dependent touched shared backing: %q, %v", content, err)
	}
	if err := catalog.Delete(parent); err != nil {
		t.Fatal(err)
	}
}

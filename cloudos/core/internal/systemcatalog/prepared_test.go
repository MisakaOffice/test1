package systemcatalog

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

func preparedArtifact(role Role, name, content string) Artifact {
	return Artifact{Role: role, Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))}
}

func TestPreparedBundlePublishesReservedInstanceAndArtifacts(t *testing.T) {
	catalog := separateCatalog(t)
	base := preparedArtifact(RoleV0, imagebundle.V0Filename, "base")
	manifest := imagebundle.Manifest{SystemID: "windows", V0: imagebundle.Member{SHA256: base.SHA256}}
	active := preparedArtifact(RoleActive, "active.vhdx", "child")
	boot := preparedArtifact(RoleBootConfig, "instance.bcd", "boot")
	var reserved, pool string
	instance, err := catalog.importWindowsBundle(context.Background(), manifest, "Windows", func(poolID, instanceID, stageDir string) ([]Artifact, error) {
		pool, reserved = poolID, instanceID
		if !validHex(pool, 16) || !validHex(reserved, 16) || stageDir != filepath.Join(catalog.BackingDir, "CloudOS/Control/WindowsPools", pool, "incoming", reserved) {
			return nil, errors.New("incorrect staging identity")
		}
		if payload, err := os.ReadFile(filepath.Join(stageDir, base.Name)); err != nil || string(payload) != "base" {
			return nil, errors.New("base unavailable during preparation")
		}
		if err := os.WriteFile(filepath.Join(stageDir, active.Name), []byte("child"), 0600); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(stageDir, boot.Name), []byte("boot"), 0600); err != nil {
			return nil, err
		}
		return []Artifact{active, boot}, nil
	}, writeTestBase)
	if err != nil || instance.InstanceID != reserved || len(instance.Artifacts) != 3 {
		t.Fatalf("prepared enrollment: %+v, %v", instance, err)
	}
	for _, artifact := range instance.Artifacts {
		if artifact.Bytes <= 0 || artifact.FileID == "" || artifact.Modified.IsZero() {
			t.Fatalf("unsigned local artifact identity: %+v", artifact)
		}
	}
	if view, err := catalog.List(); err != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != reserved || len(view.Systems[0].Artifacts) != 3 {
		t.Fatalf("prepared artifacts absent from signed catalog: %+v, %v", view, err)
	}
	if _, err := os.Stat(filepath.Join(catalog.BackingDir, "CloudOS/Systems", "Windows-"+reserved, boot.Name)); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedBundleFailureDoesNotPublishAndCleansStaging(t *testing.T) {
	callbackFailure := errors.New("callback failure")
	for _, failure := range []string{"callback", "overwrite-base", "override-role", "bad-digest"} {
		t.Run(failure, func(t *testing.T) {
			catalog := separateCatalog(t)
			base := preparedArtifact(RoleV0, imagebundle.V0Filename, "base")
			manifest := imagebundle.Manifest{SystemID: "windows", V0: imagebundle.Member{SHA256: base.SHA256}}
			var stage string
			_, err := catalog.importWindowsBundle(context.Background(), manifest, "Windows", func(_, _ string, stageDir string) ([]Artifact, error) {
				stage = stageDir
				if err := os.WriteFile(filepath.Join(stage, "active.vhdx"), []byte("child"), 0600); err != nil {
					return nil, err
				}
				if failure == "callback" {
					return nil, callbackFailure
				}
				if err := os.WriteFile(filepath.Join(stage, "instance.bcd"), []byte("boot"), 0600); err != nil {
					return nil, err
				}
				if failure == "overwrite-base" {
					if err := os.WriteFile(filepath.Join(stage, base.Name), []byte("evil"), 0600); err != nil {
						return nil, err
					}
				}
				artifacts := []Artifact{preparedArtifact(RoleActive, "active.vhdx", "child"), preparedArtifact(RoleBootConfig, "instance.bcd", "boot")}
				if failure == "override-role" {
					artifacts[0] = base
				} else if failure == "bad-digest" {
					artifacts[1].SHA256 = base.SHA256
				}
				return artifacts, nil
			}, writeTestBase)
			if err == nil || stage == "" || failure == "callback" && !errors.Is(err, callbackFailure) {
				t.Fatalf("failure was not reported: %q, %v", stage, err)
			}
			if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("known uncommitted stage was left: %v", err)
			}
			if view, err := catalog.Inventory(); err != nil || len(view.Systems) != 0 || view.PendingOperation != nil {
				t.Fatalf("failed import reached inventory: %+v, %v", view, err)
			}
		})
	}
}

func TestEnrollWithIDRejectsSignedAndUntrackedCollisions(t *testing.T) {
	catalog := separateCatalog(t)
	instanceID := enrollInstance(t, catalog, map[Role]string{RoleV0: "original"})
	request := stageInstance(t, catalog, map[Role]string{RoleV0: "new"})
	if _, err := catalog.enrollWithID(request, instanceID, nil, nil); !errors.Is(err, ErrOwnership) {
		t.Fatalf("existing signed instance was accepted: %v", err)
	}
	untracked := newID()
	if err := catalog.withStore(true, false, func(store *store, _ *state) error {
		return store.root.Mkdir(store.instanceDir(untracked), 0700)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.enrollWithID(request, untracked, nil, nil); !errors.Is(err, ErrOwnership) {
		t.Fatalf("existing unsigned directory was accepted: %v", err)
	}
	if view, err := catalog.Inventory(); err != nil || len(view.Systems) != 1 || view.Systems[0].InstanceID != instanceID || view.PendingOperation != nil {
		t.Fatalf("collision changed signed state: %+v, %v", view, err)
	}
}

func writeTestBase(targetV0, _ io.Writer) error {
	_, err := io.WriteString(targetV0, "base")
	return err
}

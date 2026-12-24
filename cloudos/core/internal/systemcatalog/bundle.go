package systemcatalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

var preparedNames = map[Role]string{RoleActive: "active.vhdx", RoleBootConfig: "instance.bcd"}

func (catalog Catalog) ImportWindowsBundle(ctx context.Context, input imagebundle.Source, manifest imagebundle.Manifest, name string) (Instance, error) {
	return catalog.ImportPreparedWindowsBundle(ctx, input, manifest, name, nil)
}

func (catalog Catalog) ImportPreparedWindowsBundle(ctx context.Context, input imagebundle.Source, manifest imagebundle.Manifest, name string, prepare func(poolID, instanceID, stageDir string) ([]Artifact, error)) (Instance, error) {
	return catalog.importWindowsBundle(ctx, manifest, name, prepare, func(targetV0, targetV1 io.Writer) error {
		return imagebundle.ExtractTo(ctx, input, manifest, targetV0, targetV1, imagebundle.Options{})
	})
}

func (catalog Catalog) importWindowsBundle(ctx context.Context, manifest imagebundle.Manifest, name string, prepare func(poolID, instanceID, stageDir string) ([]Artifact, error), extract func(io.Writer, io.Writer) error) (_ Instance, result error) {
	if !validText(name) || catalog.BackingDir == "" {
		return Instance{}, errors.New("导入需要名称和独立的映像存储分区")
	}
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	request := Enrollment{Name: strings.TrimSpace(name), OSType: "windows", Version: "V0", LineageID: manifest.SystemID + ":" + manifest.BaseIdentity(), Artifacts: []Artifact{{Role: RoleV0, Name: imagebundle.V0Filename, SHA256: manifest.V0.SHA256}}}
	request.DefaultSlot = string(manifest.DefaultSlot)
	if manifest.V1 != nil {
		if manifest.Release == nil {
			return Instance{}, errors.New("此 V1 包没有可验证的修订历史")
		}
		head, ok := manifest.Release.Latest()
		if !ok || manifest.Release.MatchImage(manifest.SystemID, manifest.V1.SHA256) != nil || head.V0Digest != manifest.BaseIdentity() {
			return Instance{}, errors.New("V1 修订记录与映像不匹配")
		}
		request.LineageID = head.LineageID
		request.V1Revision = head.Revision
		request.Version = fmt.Sprintf("V1 r%d", head.Revision)
		request.Artifacts = append(request.Artifacts, Artifact{Role: RoleV1, Name: imagebundle.V1Filename, SHA256: manifest.V1.SHA256})
	}
	stage, dir, identity, err := catalog.createStaging()
	if err != nil {
		return Instance{}, err
	}
	created := make(map[string]os.FileInfo)
	defer func() {
		if result != nil {
			result = errors.Join(result, catalog.discardBundleStage(stage, identity, created))
		}
	}()
	request.StagingID = stage
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Instance{}, err
	}
	err = func() error {
		defer root.Close()
		opened, err := root.Stat(".")
		if err != nil || !os.SameFile(identity, opened) {
			return fmt.Errorf("%w: import staging directory changed", ErrOwnership)
		}
		if err := extractBundleStage(root, request.Artifacts, created, extract); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil || prepare == nil {
			return err
		}
		poolID := filepath.Base(filepath.Dir(filepath.Dir(dir)))
		if !validHex(poolID, 16) {
			return fmt.Errorf("%w: invalid image pool identity", ErrOwnership)
		}
		artifacts, err := prepareBundleStage(root, created, func() ([]Artifact, error) { return prepare(poolID, stage, dir) })
		request.Artifacts = append(request.Artifacts, artifacts...)
		return err
	}()
	if err != nil {
		return Instance{}, err
	}
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	return catalog.enrollWithID(request, stage, identity, created)
}

func prepareBundleStage(root *os.Root, created map[string]os.FileInfo, prepare func() ([]Artifact, error)) ([]Artifact, error) {
	for _, name := range preparedNames {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: prepared output already exists or is inaccessible", ErrOwnership)
		}
	}
	artifacts, result := prepare()
	for _, name := range preparedNames {
		info, err := root.Lstat(name)
		if err == nil {
			created[name] = info
		} else if !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	if result != nil {
		return nil, result
	}
	if err := validatePreparedArtifacts(artifacts); err != nil {
		return nil, err
	}
	return artifacts, nil
}

func extractBundleStage(root *os.Root, artifacts []Artifact, created map[string]os.FileInfo, extract func(io.Writer, io.Writer) error) (result error) {
	var targets [2]io.Writer
	for index, artifact := range artifacts {
		name := artifact.Name
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		defer func() {
			info, err := file.Stat()
			if err == nil {
				created[name] = info
			}
			result = errors.Join(result, err, file.Close())
		}()
		targets[index] = file
	}
	return extract(targets[0], targets[1])
}

func validatePreparedArtifacts(artifacts []Artifact) error {
	if len(artifacts) != len(preparedNames) {
		return errors.New("preparation must return both the active image and the boot configuration")
	}
	seen := make(map[Role]bool)
	for _, artifact := range artifacts {
		if expected, ok := preparedNames[artifact.Role]; !ok || expected != artifact.Name || seen[artifact.Role] {
			return fmt.Errorf("invalid or duplicate prepared artifact role %q", artifact.Role)
		}
		seen[artifact.Role] = true
	}
	return nil
}

func (store *store) verifyStage(stage string, identity os.FileInfo, originals map[string]os.FileInfo) error {
	directory, err := store.openDir(stage)
	if err != nil {
		return err
	}
	defer directory.Close()
	opened, err := directory.Stat()
	if err != nil || !os.SameFile(identity, opened) {
		return fmt.Errorf("%w: import staging directory changed", ErrOwnership)
	}
	for name, original := range originals {
		file, info, err := store.openRegular(filepath.Join(stage, name), os.O_RDONLY)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		if !os.SameFile(original, info) || original.Size() != info.Size() || !original.ModTime().Equal(info.ModTime()) {
			return fmt.Errorf("%w: import staging artifact changed", ErrOwnership)
		}
	}
	return nil
}

func (catalog Catalog) discardBundleStage(id string, identity os.FileInfo, created map[string]os.FileInfo) error {
	return catalog.withStore(true, false, func(store *store, state *state) error {
		if pending := state.Pending; pending != nil && pending.Kind == "enroll" && pending.StagingID == id {
			return nil
		}
		stage := filepath.Join(store.poolDir, "incoming", id)
		directory, err := store.openDir(stage)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer directory.Close()
		opened, err := directory.Stat()
		if err != nil || !os.SameFile(identity, opened) {
			return fmt.Errorf("%w: import staging directory changed", ErrOwnership)
		}
		entries, err := directory.ReadDir(-1)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			original := created[entry.Name()]
			if original == nil {
				return fmt.Errorf("%w: unexpected import staging file", ErrOwnership)
			}
			file, info, err := store.openRegular(filepath.Join(stage, entry.Name()), os.O_RDONLY)
			if err != nil {
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
			if !os.SameFile(original, info) {
				return fmt.Errorf("%w: import staging file changed", ErrOwnership)
			}
		}
		for _, entry := range entries {
			if err := store.root.Remove(filepath.Join(stage, entry.Name())); err != nil {
				return err
			}
		}
		if err := errors.Join(syncDirectory(directory), directory.Close()); err != nil {
			return err
		}
		if err := store.root.Remove(stage); err != nil {
			return err
		}
		return store.syncDir(filepath.Dir(stage))
	})
}

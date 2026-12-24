package systemcatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
)

const staleActiveResetPrefix = ".active-reset-"

type checkMode int

const (
	checkLayout checkMode = iota
	checkContents
	checkEnrollment
	checkRemaining
	checkGenerated
)

func (store *store) checkDir(name string) error {
	if parent := filepath.Dir(name); name != "." && parent != "." {
		if err := store.checkDir(parent); err != nil {
			return err
		}
	}
	info, err := store.root.Lstat(name)
	if err != nil {
		return err
	}
	shared := store.root != store.control && (name == "." || name == filepath.Dir(cachelayout.Systems) || name == filepath.FromSlash(cachelayout.Control))
	if !info.IsDir() || !(privateOwner(info) || shared && trustedCacheParent(info)) {
		return fmt.Errorf("%w: %q is not a private directory", ErrOwnership, name)
	}
	return nil
}

func (store *store) checkArtifacts(directory string, instance Instance, mode checkMode) error {
	entries, err := store.entries(directory)
	if err != nil {
		return fmt.Errorf("%w: inspect backing directory: %v", ErrOwnership, err)
	}
	if entries, err = store.pruneStaleActiveTemps(directory, entries); err != nil {
		return fmt.Errorf("%w: clean stale backing temporary file: %v", ErrOwnership, err)
	}
	if len(entries) > len(instance.Artifacts) || (mode != checkRemaining && len(entries) != len(instance.Artifacts)) {
		return fmt.Errorf("%w: backing directory does not match the artifact inventory", ErrOwnership)
	}
	for _, entry := range entries {
		found := false
		for index := range instance.Artifacts {
			artifact := &instance.Artifacts[index]
			if entry.Name() != artifact.Name {
				continue
			}
			found = true
			path := filepath.Join(directory, artifact.Name)
			if err := store.checkArtifact(path, artifact, mode); err != nil {
				return fmt.Errorf("%w: %s: %v", ErrOwnership, artifact.Name, err)
			}
			break
		}
		if !found {
			return fmt.Errorf("%w: unrecorded backing file %q", ErrOwnership, entry.Name())
		}
	}
	return nil
}

// pruneStaleActiveTemps removes only the legacy temporary VHDX files left in
// an instance directory by older versions of writeInstanceActiveLeaf. They are
// never part of the artifact inventory and must be private, single-link regular
// files; anything else is left in place so the ownership check still rejects it.
func (store *store) pruneStaleActiveTemps(directory string, entries []os.DirEntry) ([]os.DirEntry, error) {
	kept := make([]os.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), staleActiveResetPrefix) {
			kept = append(kept, entry)
			continue
		}
		path := filepath.Join(directory, entry.Name())
		file, _, err := store.openRegular(path, os.O_RDONLY)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		closeErr := file.Close()
		if closeErr != nil {
			return nil, closeErr
		}
		if err := store.root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return kept, nil
}

func (store *store) checkArtifact(path string, artifact *Artifact, mode checkMode) error {
	flags := os.O_RDONLY
	if mode == checkEnrollment || mode == checkGenerated {
		flags = os.O_RDWR
	}
	file, info, err := store.openRegular(path, flags)
	if err != nil {
		return err
	}
	defer file.Close()
	if mode == checkEnrollment || mode == checkGenerated {
		if info.Size() == 0 {
			return errors.New("backing artifact is empty")
		}
		artifact.Bytes = info.Size()
		artifact.FileID = fileIdentity(file, info)
		artifact.Modified = info.ModTime().UTC()
	} else if err := artifact.checkHandle(file, info); err != nil {
		return err
	}
	if mode == checkLayout {
		return nil
	}
	hash := sha256.New()
	read, err := io.Copy(hash, file)
	if err != nil {
		return err
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if mode == checkGenerated {
		artifact.SHA256 = digest
	}
	if read != info.Size() || digest != artifact.SHA256 {
		return errors.New("backing SHA-256 differs from the inventory")
	}
	current, err := store.root.Lstat(path)
	if err != nil || !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) {
		return errors.New("backing file changed during verification")
	}
	if mode == checkEnrollment || mode == checkGenerated {
		return file.Sync()
	}
	return nil
}

func (artifact Artifact) checkHandle(file *os.File, info os.FileInfo) error {
	if fileIdentity(file, info) != artifact.FileID || info.Size() != artifact.Bytes || !info.ModTime().Equal(artifact.Modified) {
		return fmt.Errorf("%w: backing identity, length or modification time changed", ErrOwnership)
	}
	return nil
}

func (store *store) openRegular(name string, flags int) (*os.File, os.FileInfo, error) {
	info, err := store.root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || !privateOwner(info) {
		return nil, nil, fmt.Errorf("%w: %q is not a private regular file", ErrOwnership, name)
	}
	file, err := store.root.OpenFile(name, flags, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || fileIdentity(file, opened) == "" {
		file.Close()
		return nil, nil, fmt.Errorf("%w: %q changed or has another hard link", ErrOwnership, name)
	}
	if err := store.checkMount(file); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, opened, nil
}

func (store *store) openDir(name string) (*os.File, error) {
	if err := store.checkDir(name); err != nil {
		return nil, err
	}
	file, err := store.root.Open(name)
	if err != nil {
		return nil, err
	}
	if err := store.checkMount(file); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func (store *store) checkMount(file *os.File) error {
	root, err := store.root.Open(".")
	if err != nil {
		return err
	}
	defer root.Close()
	if !sameMount(root, file) {
		return fmt.Errorf("%w: %q crosses a filesystem boundary", ErrOwnership, file.Name())
	}
	return nil
}

func (store *store) entries(name string) ([]os.DirEntry, error) {
	directory, err := store.openDir(name)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	return directory.ReadDir(-1)
}

func (store *store) syncDir(name string) error {
	directory, err := store.openDir(name)
	if err != nil {
		return err
	}
	return errors.Join(syncDirectory(directory), directory.Close())
}

func (store *store) readFile(name string, limit int64) ([]byte, error) {
	file, _, err := store.openRegular(name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(content)) > limit {
		return nil, fmt.Errorf("%s is too large", name)
	}
	return content, err
}

func (store *store) exists(name string) (bool, error) {
	_, err := store.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (state *state) deleteGuard(id string) error {
	if state.Instances[id].BootDeploymentReserved {
		return fmt.Errorf("%w: 此实例已保留专属 ESP/UEFI 引导资源，不能只删除系统盘", ErrReferenced)
	}
	if active, exists := state.Activities[id]; exists {
		return fmt.Errorf("%w: %s", ErrBusy, active.Kind)
	}
	for _, artifact := range state.Instances[id].Artifacts {
		if artifact.Role == RoleDraft {
			return ErrDraft
		}
	}
	for _, instance := range state.Instances {
		if slices.Contains(instance.DependsOn, id) {
			return ErrReferenced
		}
	}
	return nil
}

func (state *state) requireIdle() error {
	if state.Pending != nil {
		return fmt.Errorf("%w: interrupted %s for %s must be recovered first", ErrBusy, state.Pending.Kind, state.Pending.InstanceID)
	}
	return nil
}

func (store *store) resumeBeforeMutation(state *state) error {
	if state.PoolID == "" {
		return state.requireIdle()
	}
	return store.recover(state)
}

func (store *store) recover(state *state) error {
	pending := state.Pending
	if pending == nil {
		return nil
	}
	var err error
	if pending.Kind == "win-save" || pending.Kind == "win-discard" {
		err = store.finishWindowsResolution(state, pending)
	} else if pending.Kind == "enroll" {
		err = store.finishEnrollment(state, pending, checkContents)
	} else {
		err = store.finishDelete(state, pending, false)
	}
	if err != nil {
		return fmt.Errorf("%s transaction for %s requires recovery: %w", pending.Kind, pending.InstanceID, err)
	}
	return nil
}

func (store *store) checkParents(paths ...string) error {
	for _, name := range paths {
		parent := filepath.Dir(name)
		directory, err := store.openDir(parent)
		if err != nil {
			return err
		}
		if err := directory.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (store *store) finishEnrollment(state *state, pending *transaction, mode checkMode) error {
	for _, id := range pending.Instance.DependsOn {
		if err := store.checkArtifacts(store.instanceDir(id), state.Instances[id], checkLayout); err != nil {
			return err
		}
	}
	stage := filepath.Join(store.poolDir, "incoming", pending.StagingID)
	live := store.instanceDir(pending.InstanceID)
	if err := store.checkParents(stage, live); err != nil {
		return err
	}
	staged, stageErr := store.exists(stage)
	installed, liveErr := store.exists(live)
	if err := errors.Join(stageErr, liveErr); err != nil {
		return err
	}
	if staged == installed {
		return fmt.Errorf("%w: expected exactly one staged or installed directory", ErrOwnership)
	}
	backing := live
	if staged {
		backing = stage
	}
	if err := store.checkArtifacts(backing, *pending.Instance, mode); err != nil {
		return err
	}
	if staged {
		if err := store.root.Rename(stage, live); err != nil {
			return err
		}
	}
	if err := errors.Join(store.syncDir(filepath.Dir(stage)), store.syncDir(filepath.Dir(live))); err != nil {
		return err
	}
	state.Instances[pending.InstanceID] = *pending.Instance
	state.Pending = nil
	return store.save(state)
}

func (store *store) finishDelete(state *state, pending *transaction, verified bool) error {
	id := pending.InstanceID
	instance := state.Instances[id]
	live := store.instanceDir(id)
	trash := filepath.Join(store.poolDir, "trash", id)
	if err := store.checkParents(live, trash); err != nil {
		return err
	}
	liveExists, liveErr := store.exists(live)
	trashExists, trashErr := store.exists(trash)
	if err := errors.Join(liveErr, trashErr); err != nil {
		return err
	}
	if !pending.Detached {
		if liveExists == trashExists {
			return fmt.Errorf("%w: expected exactly one live or quarantined directory", ErrOwnership)
		}
		backing := trash
		if liveExists {
			backing = live
		}
		mode := checkContents
		if verified {
			mode = checkLayout
		}
		if err := store.checkArtifacts(backing, instance, mode); err != nil {
			return err
		}
		if liveExists {
			if err := store.root.Rename(live, trash); err != nil {
				return err
			}
		}
		if err := store.checkArtifacts(trash, instance, checkLayout); err != nil {
			return err
		}
		if err := errors.Join(store.syncDir(filepath.Dir(live)), store.syncDir(filepath.Dir(trash))); err != nil {
			return err
		}
		pending.Detached = true
		if err := store.save(state); err != nil {
			return err
		}
		trashExists, liveExists = true, false
		verified = true
	}
	if liveExists {
		return fmt.Errorf("%w: live backing reappeared during deletion", ErrOwnership)
	}
	if trashExists {
		mode := checkRemaining
		if verified {
			mode = checkLayout
		}
		if err := store.checkArtifacts(trash, instance, mode); err != nil {
			return err
		}
		for _, artifact := range instance.Artifacts {
			if err := store.root.Remove(filepath.Join(trash, artifact.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := store.syncDir(trash); err != nil {
			return err
		}
		if err := store.root.Remove(trash); err != nil {
			return err
		}
	}
	if err := store.syncDir(filepath.Dir(trash)); err != nil {
		return err
	}
	if state.DefaultInstanceID == id {
		state.DefaultInstanceID = ""
	}
	delete(state.Instances, id)
	state.Pending = nil
	return store.save(state)
}

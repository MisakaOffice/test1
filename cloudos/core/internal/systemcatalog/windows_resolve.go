package systemcatalog

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"clouddesktop/cloudos/core/internal/imagebundle"
)

type WindowsResolution struct {
	InstanceID string
	Action     string
	Slot       string
	Revision   uint64
	ActiveID   string
}

func (instance Instance) artifact(role Role) Artifact {
	for _, item := range instance.Artifacts {
		if item.Role == role {
			return item
		}
	}
	return Artifact{}
}

func (instance Instance) windowsActiveID() string {
	if instance.WindowsMode() != "persist" || !bootReturnEligible(instance) {
		return ""
	}
	active := instance.artifact(RoleActive)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%s:%d", instance.InstanceID, active.FileID, active.SHA256, active.Modified.UnixNano()))))
}

func windowsTarget(old Instance, save bool) (Instance, error) {
	if !bootReturnEligible(old) || old.WindowsMode() != "persist" || len(old.DependsOn) != 0 || old.DefaultSlot != "V0" && old.DefaultSlot != "V1" {
		return Instance{}, ErrOwnership
	}
	if old.artifact(RoleDraft).Name != "" {
		return Instance{}, ErrDraft
	}
	next := old
	next.DefaultMode = "restore"
	next.Artifacts = slices.Clone(old.Artifacts)
	if save {
		if old.DefaultSlot == "V0" && old.V1Revision != 0 {
			return Instance{}, errors.New("当前工作盘来自 V0，不能覆盖已有 V1")
		}
		if old.V1Revision >= 1<<53-1 {
			return Instance{}, errors.New("V1 修订号已达上限")
		}
		if old.V1Revision == 0 {
			next.Artifacts = append(next.Artifacts, Artifact{Role: RoleV1, Name: imagebundle.V1Filename})
		}
		next.DefaultSlot = "V1"
		next.V1Revision++
		next.Version = fmt.Sprintf("V1 r%d", next.V1Revision)
	}
	return next, nil
}

func resolutionFiles(instance Instance, save bool) []Artifact {
	var files []Artifact
	for _, item := range instance.Artifacts {
		if item.Role == RoleActive || save && item.Role == RoleV1 {
			files = append(files, item)
		}
	}
	return files
}

func (state *state) validateWindowsResolution(pending *transaction) error {
	if pending.Instance == nil || state.PoolID == "" || !validHex(pending.StagingID, 16) || len(state.Activities) != 0 {
		return ErrOwnership
	}
	old, next := state.Instances[pending.InstanceID], *pending.Instance
	if pending.Detached {
		old, next = next, old
	}
	if err := errors.Join(validateInstance(*pending.Instance), validateInventory(*pending.Instance)); err != nil {
		return err
	}
	save := pending.Kind == "win-save"
	expected, err := windowsTarget(old, save)
	if err != nil {
		return err
	}
	for index, item := range expected.Artifacts {
		if item.Role == RoleActive || save && item.Role == RoleV1 {
			replacement := next.artifact(item.Role)
			if replacement.Name != item.Name || replacement.FileID == item.FileID {
				return ErrOwnership
			}
			expected.Artifacts[index] = replacement
		}
	}
	if !reflect.DeepEqual(expected, next) {
		return ErrOwnership
	}
	return nil
}

func (store *store) sealWindowsStage(stage string, old Instance, save bool) (Instance, error) {
	next, err := windowsTarget(old, save)
	if err != nil {
		return Instance{}, err
	}
	outputs := Instance{Artifacts: resolutionFiles(next, save)}
	if err := store.checkArtifacts(stage, outputs, checkGenerated); err != nil {
		return Instance{}, err
	}
	for index, item := range next.Artifacts {
		if replacement := outputs.artifact(item.Role); replacement.Name != "" {
			next.Artifacts[index] = replacement
		}
	}
	return next, errors.Join(store.syncDir(stage), store.syncDir(filepath.Dir(stage)))
}

func (catalog Catalog) ResolveWindows(ctx context.Context, request WindowsResolution, build func(string, Instance, map[Role]*os.File, *os.Root) error) (Instance, error) {
	id, save := request.InstanceID, request.Action == "save"
	if build == nil || !validHex(id, 16) || !validHex(request.ActiveID, 32) || !save && request.Action != "discard" {
		return Instance{}, errors.New("无效的工作盘处理请求")
	}
	var result Instance
	err := catalog.withStore(true, false, func(store *store, state *state) error {
		old := state.Instances[id]
		if old.windowsActiveID() != request.ActiveID || old.DefaultSlot != request.Slot || old.V1Revision != request.Revision {
			return errors.New("工作盘或还原点已变化，请刷新后重新确认")
		}
		if err := state.requireIdle(); err != nil {
			return err
		}
		for _, row := range state.Instances {
			if slices.Contains(row.DependsOn, id) {
				return ErrReferenced
			}
		}
		target, err := windowsTarget(old, save)
		if err != nil {
			return err
		}
		stageID := newID()
		stage := filepath.Join(store.poolDir, "incoming", stageID)
		if err := store.root.Mkdir(stage, 0700); err != nil {
			return err
		}
		defer func() {
			if state.Pending == nil && result.InstanceID == "" {
				for _, item := range resolutionFiles(target, save) {
					store.root.Remove(filepath.Join(stage, item.Name))
				}
				store.root.Remove(stage)
			}
		}()
		err = store.withVerifiedWindowsFiles(ctx, state, id, func(pool string, instance Instance, files map[Role]*os.File) error {
			root, err := store.root.OpenRoot(stage)
			if err != nil {
				return err
			}
			return errors.Join(build(pool, instance, files, root), root.Close())
		})
		if err != nil {
			return err
		}
		next, err := store.sealWindowsStage(stage, old, save)
		if err != nil || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		state.Pending = &transaction{Operation: Operation{Kind: "win-" + request.Action, InstanceID: id}, StagingID: stageID, Instance: &next}
		if err := store.save(state); err != nil {
			return err
		}
		if err := store.recover(state); err != nil {
			return err
		}
		result = state.Instances[id]
		return nil
	})
	return result, err
}

func (store *store) finishWindowsResolution(state *state, pending *transaction) error {
	id, save := pending.InstanceID, pending.Kind == "win-save"
	live := store.instanceDir(id)
	stage := filepath.Join(store.poolDir, "incoming", pending.StagingID)
	if err := store.checkParents(stage, live); err != nil {
		return err
	}
	if !pending.Detached {
		old, next := state.Instances[id], *pending.Instance
		if err := store.installWindowsFiles(stage, live, old, next, save); err != nil {
			return err
		}
		state.Instances[id], pending.Instance, pending.Detached = next, &old, true
		if err := store.save(state); err != nil {
			return err
		}
	}
	control := *store
	control.root = store.control
	confirmed, err := control.load(false)
	if err != nil || !reflect.DeepEqual(confirmed, state) {
		return errors.Join(ErrOwnership, err)
	}
	if err := store.checkArtifacts(live, state.Instances[id], checkLayout); err != nil {
		return err
	}
	for _, item := range resolutionFiles(state.Instances[id], save) {
		if err := store.checkArtifact(filepath.Join(live, item.Name), &item, checkContents); err != nil {
			return err
		}
	}
	if exists, err := store.exists(stage); err != nil {
		return err
	} else if exists {
		backup := Instance{Artifacts: resolutionFiles(*pending.Instance, save)}
		for index := range backup.Artifacts {
			backup.Artifacts[index].Name = "old-" + backup.Artifacts[index].Name
		}
		if err := store.checkArtifacts(stage, backup, checkRemaining); err != nil {
			return err
		}
		for _, item := range backup.Artifacts {
			if err := store.root.Remove(filepath.Join(stage, item.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := store.root.Remove(stage); err != nil {
			return err
		}
	}
	if err := store.syncDir(filepath.Dir(stage)); err != nil {
		return err
	}
	state.Pending = nil
	if err := store.save(state); err != nil {
		return err
	}
	roles := make([]Role, 0, 2)
	for _, item := range resolutionFiles(state.Instances[id], save) {
		roles = append(roles, item.Role)
	}
	store.recordBootReceipts(state, id, roles...)
	return nil
}

func (store *store) installWindowsFiles(stage, live string, old, next Instance, save bool) error {
	var moves [][2]string
	var staged, installed Instance
	for _, item := range next.Artifacts {
		if item.Role != RoleActive && (!save || item.Role != RoleV1) {
			installed.Artifacts = append(installed.Artifacts, item)
			continue
		}
		before := old.artifact(item.Role)
		source := filepath.Join(stage, item.Name)
		target := filepath.Join(live, item.Name)
		backup := filepath.Join(stage, "old-"+item.Name)
		available, sourceErr := store.exists(source)
		retired, backupErr := store.exists(backup)
		if err := errors.Join(sourceErr, backupErr); err != nil {
			return err
		}
		if retired {
			if before.Name == "" {
				return ErrOwnership
			}
			before.Name = "old-" + before.Name
			staged.Artifacts = append(staged.Artifacts, before)
		} else if before.Name != "" {
			if !available {
				return ErrOwnership
			}
			installed.Artifacts = append(installed.Artifacts, before)
			moves = append(moves, [2]string{target, backup})
		}
		if available {
			staged.Artifacts = append(staged.Artifacts, item)
			moves = append(moves, [2]string{source, target})
		} else {
			installed.Artifacts = append(installed.Artifacts, item)
		}
	}
	if err := store.checkArtifacts(live, installed, checkLayout); err != nil {
		return err
	}
	if err := store.checkArtifacts(stage, staged, checkContents); err != nil {
		return err
	}
	for _, move := range moves {
		if exists, err := store.exists(move[1]); err != nil || exists {
			return errors.Join(ErrOwnership, err)
		}
		if err := store.root.Rename(move[0], move[1]); err != nil {
			return err
		}
		if err := errors.Join(store.syncDir(live), store.syncDir(stage)); err != nil {
			return err
		}
	}
	return store.checkArtifacts(live, next, checkLayout)
}

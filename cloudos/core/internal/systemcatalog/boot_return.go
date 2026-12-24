package systemcatalog

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

var firmwareEntryName = regexp.MustCompile(`^Boot[0-9A-F]{4}$`)

type WindowsBootReceipt struct {
	InstanceID, Token, FirmwareEntry, Mode, TargetSlot, PoolID string
}

func (catalog Catalog) PendingWindowsBoot() (*WindowsBootReceipt, error) {
	var receipt *WindowsBootReceipt
	err := catalog.withControl(false, false, func(_ *store, state *state) error {
		for id, pending := range state.Activities {
			if pending.VerifiedBoot && pending.FirmwareEntry != "" {
				receipt = &WindowsBootReceipt{InstanceID: id, Token: pending.Token, FirmwareEntry: pending.FirmwareEntry, Mode: state.Instances[id].WindowsMode(), TargetSlot: pending.TargetSlot, PoolID: state.PoolID}
			}
		}
		return nil
	})
	return receipt, err
}

func bootReturnEligible(instance Instance) bool {
	var active, config bool
	for _, artifact := range instance.Artifacts {
		active = active || artifact.Role == RoleActive
		config = config || artifact.Role == RoleBootConfig
	}
	return instance.BootDeploymentReserved && instance.OSType == "windows" && active && config
}

// BeginVerifiedInstanceBoot records a boot only after verify independently
// checks the deployed ESP, firmware entry and registered boot chain. The
// borrowed read-only handles expire on return; verify must not initiate boot.
func (catalog Catalog) BeginVerifiedInstanceBoot(id string, verify func(string, Instance, map[Role]*os.File) error) (string, error) {
	return catalog.BeginVerifiedInstanceBootContext(context.Background(), id, verify)
}

func (catalog Catalog) BeginVerifiedInstanceBootContext(ctx context.Context, id string, verify func(string, Instance, map[Role]*os.File) error) (string, error) {
	return catalog.beginVerifiedBoot(ctx, id, verify, nil)
}

func (catalog Catalog) BeginWindowsBoot(ctx context.Context, id, targetSlot string, verify func(string, Instance, map[Role]*os.File) (string, error)) (string, error) {
	if verify == nil {
		return "", errors.New("Windows deployment verifier is required")
	}
	receipt := &activity{TargetSlot: targetSlot}
	return catalog.beginVerifiedBoot(ctx, id, func(pool string, instance Instance, files map[Role]*os.File) error {
		entry, err := verify(pool, instance, files)
		if err != nil {
			return err
		}
		if !firmwareEntryName.MatchString(entry) {
			return errors.New("invalid Windows firmware entry")
		}
		receipt.FirmwareEntry = entry
		return nil
	}, receipt)
}

func (catalog Catalog) beginVerifiedBoot(ctx context.Context, id string, verify func(string, Instance, map[Role]*os.File) error, receipt *activity) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	if verify == nil {
		return "", errors.New("boot deployment verifier is required")
	}
	var token string
	err := catalog.withStore(true, false, func(store *store, state *state) error {
		if err := store.withVerifiedWindowsFiles(ctx, state, id, verify); err != nil {
			return err
		}
		token = newID()
		pending := activity{Kind: ActivityPendingBoot, Token: token, VerifiedBoot: true}
		if receipt != nil {
			pending.FirmwareEntry, pending.TargetSlot = receipt.FirmwareEntry, receipt.TargetSlot
		}
		state.Activities[id] = pending
		return store.save(state)
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (store *store) withVerifiedWindowsFiles(ctx context.Context, state *state, id string, verify func(string, Instance, map[Role]*os.File) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := state.requireIdle(); err != nil {
		return err
	}
	if len(state.Activities) != 0 {
		return ErrBusy
	}
	instance, exists := state.Instances[id]
	if !exists {
		return ErrNotFound
	}
	if state.PoolID == "" || !bootReturnEligible(instance) {
		return fmt.Errorf("%w: verified boot requires a reserved Windows instance with active disk and boot config in its registered pool", ErrOwnership)
	}
	directory := store.instanceDir(id)
	if err := store.checkArtifacts(directory, instance, checkLayout); err != nil {
		return err
	}
	files := make(map[Role]*os.File, len(instance.Artifacts))
	buffer := make([]byte, 2<<20)
	receipts := store.loadBootReceipts()
	var verified [][]byte
	for _, artifact := range instance.Artifacts {
		file, info, err := store.openRegular(filepath.Join(directory, artifact.Name), os.O_RDONLY)
		if err != nil {
			return fmt.Errorf("%w: open %s: %v", ErrOwnership, artifact.Role, err)
		}
		defer file.Close()
		if err := artifact.checkHandle(file, info); err != nil {
			return err
		}
		files[artifact.Role] = file
		receipt := store.bootReceipt(state.PoolID, id, artifact, info)
		if changeStamp(info) >= 0 && receipts.has(receipt) {
			continue
		}
		digest, err := bootDigest(ctx, file, artifact.Bytes, buffer)
		if err != nil {
			return err
		}
		if digest != artifact.SHA256 {
			return fmt.Errorf("%w: registered digest mismatch for %s", ErrOwnership, artifact.Role)
		}
		if after, err := file.Stat(); err == nil && changeStamp(after) >= 0 && hmac.Equal(receipt, store.bootReceipt(state.PoolID, id, artifact, after)) {
			verified = append(verified, receipt)
		}
	}
	view := instance
	view.Artifacts, view.DependsOn = slices.Clone(instance.Artifacts), slices.Clone(instance.DependsOn)
	if err := verify(state.PoolID, view, files); err != nil {
		return err
	}
	if err := store.checkArtifacts(directory, instance, checkLayout); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_ = store.saveBootReceipts(state, receipts, verified)
	return nil
}

func bootDigest(ctx context.Context, file io.ReaderAt, size int64, buffer []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if size <= int64(len(buffer)) {
		if _, err := file.ReadAt(buffer[:size], 0); err != nil {
			return "", err
		}
		digest := sha256.Sum256(buffer[:size])
		return hex.EncodeToString(digest[:]), ctx.Err()
	}
	chunks := make(chan []byte)
	result := make(chan string)
	go func() {
		hash := sha256.New()
		for chunk := range chunks {
			hash.Write(chunk)
		}
		result <- hex.EncodeToString(hash.Sum(nil))
	}()
	half := len(buffer) / 2
	current, next := buffer[:half], buffer[half:]
	var err error
	for offset := int64(0); offset < size; {
		if err = ctx.Err(); err != nil {
			break
		}
		chunk := current[:min(int64(len(current)), size-offset)]
		if _, err = file.ReadAt(chunk, offset); err != nil {
			break
		}
		chunks <- chunk
		current, next = next, current
		offset += int64(len(chunk))
	}
	close(chunks)
	digest := <-result
	if err != nil {
		return "", err
	}
	return digest, ctx.Err()
}

// FinishVerifiedInstanceBoot must be called after external writers have stopped.
// It commits only the verified active disk measurements and consumes the token.
func (catalog Catalog) FinishVerifiedInstanceBoot(id, token string, verify func(io.ReaderAt) error) error {
	return catalog.FinishVerifiedWindowsReturn(id, token, "", verify)
}

func (catalog Catalog) FinishVerifiedWindowsReturn(id, token, mode string, verify func(io.ReaderAt) error) error {
	if err := checkID(id); err != nil {
		return err
	}
	return catalog.withStore(true, false, func(store *store, state *state) error {
		if err := state.requireIdle(); err != nil {
			return err
		}
		instance, exists := state.Instances[id]
		if !exists {
			return ErrNotFound
		}
		recorded := state.Activities[id]
		if !recorded.VerifiedBoot || recorded.Kind != ActivityPendingBoot || recorded.Token != token {
			return errors.New("no matching verified boot activity")
		}
		if recorded.FirmwareEntry != "" && mode != "" && mode != instance.WindowsMode() {
			return errors.New("Windows return mode does not match signed receipt")
		}
		if mode != "" {
			if mode != "restore" && mode != "persist" || instance.DefaultMode != "" && instance.DefaultMode != mode {
				return errors.New("boot receipt conflicts with selected Windows mode")
			}
			instance.DefaultMode = mode
		}
		active, err := store.readBootReturnActive(instance, verify)
		if err != nil {
			return err
		}
		if recorded.FirmwareEntry != "" && mode == "" {
			return errors.New("Windows return mode is required")
		}
		if recorded.TargetSlot != "" {
			instance.DefaultSlot = recorded.TargetSlot
		}
		for index := range instance.Artifacts {
			if instance.Artifacts[index].Role == RoleActive {
				instance.Artifacts[index] = active
				break
			}
		}
		state.Instances[id] = instance
		delete(state.Activities, id)
		if err := store.save(state); err != nil {
			return err
		}
		store.recordBootReceipts(state, id, RoleActive)
		return nil
	})
}

// ReconcileExternalWindowsReturn records a Windows boot that was launched
// directly by the UEFI default-boot selector without a catalog-created
// one-shot BootNext receipt. The registered active disk must still be the same
// file and chain exclusively to the currently selected restore point.
func (catalog Catalog) ReconcileExternalWindowsReturn(id, mode string, verify func(io.ReaderAt) error, reset func(string) error) error {
	if err := checkID(id); err != nil {
		return err
	}
	if verify == nil || (mode != "restore" && mode != "persist") {
		return errors.New("invalid external Windows return request")
	}
	return catalog.withStore(true, false, func(store *store, state *state) error {
		if err := state.requireIdle(); err != nil {
			return err
		}
		if len(state.Activities) != 0 {
			return ErrBusy
		}
		instance, exists := state.Instances[id]
		if !exists {
			return ErrNotFound
		}
		if !bootReturnEligible(instance) || instance.WindowsMode() != mode {
			return fmt.Errorf("%w: external boot return does not match the registered Windows instance", ErrOwnership)
		}
		directory := store.instanceDir(id)
		activeIndex := slices.IndexFunc(instance.Artifacts, func(artifact Artifact) bool { return artifact.Role == RoleActive })
		if activeIndex < 0 {
			return fmt.Errorf("%w: no registered active disk", ErrOwnership)
		}
		if err := store.checkExternalReturnFiles(directory, instance); err != nil {
			return err
		}
		activePath := filepath.Join(directory, instance.Artifacts[activeIndex].Name)
		verifyActive := func() (*os.File, os.FileInfo, error) {
			file, info, err := store.openRegular(activePath, os.O_RDONLY)
			if err != nil {
				return nil, nil, err
			}
			if info.Size() <= 0 || fileIdentity(file, info) != instance.Artifacts[activeIndex].FileID {
				return nil, nil, errors.Join(fmt.Errorf("%w: active disk was replaced", ErrOwnership), file.Close())
			}
			if err := verify(io.NewSectionReader(file, 0, info.Size())); err != nil {
				return nil, nil, errors.Join(err, file.Close())
			}
			return file, info, nil
		}
		file, info, err := verifyActive()
		if err != nil {
			return err
		}
		if reset == nil {
			unchanged := info.Size() == instance.Artifacts[activeIndex].Bytes && info.ModTime().UTC().Equal(instance.Artifacts[activeIndex].Modified)
			if closeErr := file.Close(); closeErr != nil {
				return closeErr
			}
			if unchanged {
				return nil
			}
		} else if err := file.Close(); err != nil {
			return err
		}
		if reset != nil {
			if err := reset(directory); err != nil {
				return err
			}
		}
		file, info, err = verifyActive()
		if err != nil {
			return err
		}
		defer file.Close()
		hash := sha256.New()
		read, err := io.Copy(hash, io.NewSectionReader(file, 0, info.Size()))
		if err != nil || read != info.Size() {
			return errors.Join(fmt.Errorf("%w: active disk changed during return verification", ErrOwnership), err)
		}
		active := instance.Artifacts[activeIndex]
		active.Bytes = info.Size()
		active.FileID = fileIdentity(file, info)
		active.Modified = info.ModTime().UTC()
		active.SHA256 = hex.EncodeToString(hash.Sum(nil))
		instance.Artifacts = slices.Clone(instance.Artifacts)
		instance.Artifacts[activeIndex] = active
		state.Instances[id] = instance
		if err := store.save(state); err != nil {
			return err
		}
		store.recordBootReceipts(state, id, RoleActive)
		return nil
	})
}

func (store *store) checkExternalReturnFiles(directory string, instance Instance) error {
	entries, err := store.entries(directory)
	if err != nil {
		return fmt.Errorf("%w: inspect backing directory: %v", ErrOwnership, err)
	}
	if entries, err = store.pruneStaleActiveTemps(directory, entries); err != nil {
		return fmt.Errorf("%w: clean stale backing temporary file: %v", ErrOwnership, err)
	}
	if len(entries) != len(instance.Artifacts) {
		return fmt.Errorf("%w: backing directory does not match the artifact inventory", ErrOwnership)
	}
	for _, entry := range entries {
		index := slices.IndexFunc(instance.Artifacts, func(artifact Artifact) bool { return artifact.Name == entry.Name() })
		if index < 0 {
			return fmt.Errorf("%w: unrecorded backing file %q", ErrOwnership, entry.Name())
		}
		artifact := instance.Artifacts[index]
		if artifact.Role == RoleActive {
			info, err := store.root.Lstat(filepath.Join(directory, artifact.Name))
			if err != nil || !info.Mode().IsRegular() || !privateOwner(info) {
				return errors.Join(fmt.Errorf("%w: invalid active disk %q", ErrOwnership, artifact.Name), err)
			}
			continue
		}
		path := filepath.Join(directory, artifact.Name)
		if err := store.checkArtifact(path, &artifact, checkLayout); err != nil {
			return errors.Join(fmt.Errorf("%w: %s: %v", ErrOwnership, artifact.Name, err), err)
		}
	}
	return nil
}

// readBootReturnActive measures the registered leaf under the caller's pool
// and control locks. The result is an observation, not authority to save it.
func (store *store) readBootReturnActive(instance Instance, verify func(io.ReaderAt) error) (Artifact, error) {
	if verify == nil {
		return Artifact{}, errors.New("active disk verifier is required")
	}
	index := slices.IndexFunc(instance.Artifacts, func(artifact Artifact) bool { return artifact.Role == RoleActive })
	if index < 0 {
		return Artifact{}, fmt.Errorf("%w: no registered active disk", ErrOwnership)
	}
	directory := store.instanceDir(instance.InstanceID)
	if err := store.checkDir(directory); err != nil {
		return Artifact{}, err
	}
	active := instance.Artifacts[index]
	file, info, err := store.openRegular(filepath.Join(directory, active.Name), os.O_RDONLY)
	if err != nil {
		return Artifact{}, fmt.Errorf("%w: open active disk: %v", ErrOwnership, err)
	}
	defer file.Close()
	if info.Size() <= 0 || fileIdentity(file, info) != active.FileID {
		return Artifact{}, fmt.Errorf("%w: empty or replaced active disk", ErrOwnership)
	}
	active.Bytes, active.Modified = info.Size(), info.ModTime().UTC()
	instance.Artifacts = slices.Clone(instance.Artifacts)
	instance.Artifacts[index] = active
	if err := store.checkArtifacts(directory, instance, checkLayout); err != nil {
		return Artifact{}, err
	}
	if err := verify(io.NewSectionReader(file, 0, active.Bytes)); err != nil {
		return Artifact{}, err
	}
	hash := sha256.New()
	read, err := io.Copy(hash, io.NewSectionReader(file, 0, active.Bytes))
	if err != nil {
		return Artifact{}, err
	}
	if read != active.Bytes {
		return Artifact{}, fmt.Errorf("%w: active disk length changed during verification", ErrOwnership)
	}
	if err := store.checkArtifacts(directory, instance, checkLayout); err != nil {
		return Artifact{}, err
	}
	active.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return active, nil
}

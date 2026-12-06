package systemcatalog

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	stateFile = "catalog.json"
	keyFile   = "catalog.key"
	lockFile  = "catalog.lock"
	poolSeal  = ".pool-binding"
)

var backingDirectories = [...]string{"incoming", "instances", "trash"}

type state struct {
	PoolID            string              `json:"poolId,omitempty"`
	SchemaVersion     int                 `json:"schemaVersion"`
	DefaultInstanceID string              `json:"defaultInstanceId"`
	Instances         map[string]Instance `json:"instances"`
	Activities        map[string]activity `json:"activities"`
	Pending           *transaction        `json:"pending,omitempty"`
}

type activity struct {
	Kind  ActivityKind `json:"kind"`
	Token string       `json:"token"`
}

type transaction struct {
	Operation
	StagingID string    `json:"stagingId,omitempty"`
	Instance  *Instance `json:"instance,omitempty"`
	Detached  bool      `json:"detached,omitempty"`
}

type signedState struct {
	Payload json.RawMessage `json:"payload"`
	MAC     string          `json:"hmacSha256"`
}

type store struct {
	root    *os.Root
	control *os.Root
	key     []byte
}

func (catalog Catalog) withStore(write, create bool, action func(*store, *state) error) error {
	return catalog.withControl(write, create, func(store *store, state *state) error {
		return catalog.withBacking(store, state, write, create, action)
	})
}

func (catalog Catalog) withControl(write, create bool, action func(*store, *state) error) error {
	if catalog.Dir == "" {
		return errors.New("catalog directory is required")
	}
	directory, err := filepath.Abs(catalog.Dir)
	if err != nil {
		return err
	}
	if create {
		if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		parent, err := os.Open(filepath.Dir(directory))
		if err != nil {
			return err
		}
		err = errors.Join(syncDirectory(parent), parent.Close())
		if err != nil {
			return err
		}
	}
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) && !create {
		if write {
			return ErrNotFound
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || !privateOwner(info) {
		return fmt.Errorf("%w: catalog root must be a private, real directory", ErrOwnership)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return fmt.Errorf("%w: catalog root changed", ErrOwnership)
	}
	store := &store{root: root, control: root}
	if create {
		exists, err := store.exists(lockFile)
		if err != nil {
			return err
		}
		if !exists {
			if err := store.checkUninitialized(false); err != nil {
				return err
			}
			file, err := root.OpenFile(lockFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err == nil {
				err = file.Close()
			}
			if err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
	}
	openMode := os.O_RDONLY
	if write {
		openMode = os.O_RDWR
	}
	lock, _, err := store.openRegular(lockFile, openMode)
	if errors.Is(err, os.ErrNotExist) && !create {
		if err := store.checkUninitialized(true); err != nil {
			return err
		}
		if write {
			return ErrNotFound
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("open catalog lock: %w", err)
	}
	defer lock.Close()
	if err := lockCatalog(lock, write); err != nil {
		return err
	}
	state, err := store.load(create)
	if err != nil {
		return err
	}
	return action(store, state)
}

func (catalog Catalog) withBacking(store *store, state *state, write, create bool, action func(*store, *state) error) error {
	if catalog.BackingDir == "" {
		if state.PoolID != "" {
			return errors.New("this catalog requires its registered image pool")
		}
		if create {
			if err := store.prepareBacking(false); err != nil {
				return err
			}
		}
		return action(store, state)
	}
	basePath := filepath.Clean(catalog.BackingDir)
	if !filepath.IsAbs(basePath) || basePath == store.control.Name() {
		return errors.New("invalid separate image pool")
	}
	initializing := state.PoolID == ""
	if initializing {
		if len(state.Instances) != 0 || state.Pending != nil {
			return errors.New("cannot relocate an existing system catalog")
		}
		if !create {
			if !write {
				return action(store, state)
			}
			return errors.New("image pool not initialized")
		}
		if err := os.Mkdir(basePath, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	baseInfo, err := os.Lstat(basePath)
	if err != nil || !baseInfo.IsDir() || !privateOwner(baseInfo) {
		return fmt.Errorf("%w: image pool parent unavailable or not private", ErrOwnership)
	}
	base, err := os.OpenRoot(basePath)
	if err != nil {
		return err
	}
	defer base.Close()
	opened, err := base.Stat(".")
	controlInfo, controlErr := store.control.Stat(".")
	if err != nil || controlErr != nil || !os.SameFile(baseInfo, opened) || os.SameFile(controlInfo, opened) {
		return fmt.Errorf("%w: image pool parent changed or aliases catalog control", ErrOwnership)
	}
	baseStore := *store
	baseStore.root = base
	poolID := state.PoolID
	if initializing {
		poolID = newID()
		if err := base.Mkdir(poolID, 0700); err != nil {
			return fmt.Errorf("create exclusive image pool: %w", err)
		}
	}
	directory, err := baseStore.openDir(poolID)
	if err != nil {
		return fmt.Errorf("%w: registered image pool unavailable: %v", ErrOwnership, err)
	}
	defer directory.Close()
	pool, err := base.OpenRoot(poolID)
	if err != nil {
		return err
	}
	defer pool.Close()
	poolInfo, err := pool.Stat(".")
	dirInfo, dirErr := directory.Stat()
	if err != nil || dirErr != nil || !os.SameFile(poolInfo, dirInfo) {
		return fmt.Errorf("%w: image pool changed", ErrOwnership)
	}
	store.root = pool
	seal := store.sign([]byte("image-pool\x00" + poolID))
	if initializing {
		if err := store.initializePool(&baseStore, seal); err != nil {
			return err
		}
		state.PoolID = poolID
		if err := store.save(state); err != nil {
			return err
		}
	} else {
		bound, err := store.readFile(poolSeal, sha256.Size)
		if err != nil || !hmac.Equal(seal, bound) {
			return fmt.Errorf("%w: image pool binding cannot be verified", ErrOwnership)
		}
		for _, name := range backingDirectories {
			directory, err := store.openDir(name)
			if err != nil {
				return fmt.Errorf("%w: registered image pool layout unavailable: %v", ErrOwnership, err)
			}
			if err := directory.Close(); err != nil {
				return err
			}
		}
	}
	return action(store, state)
}

func (store *store) initializePool(base *store, seal []byte) error {
	if err := store.prepareBacking(true); err != nil {
		return err
	}
	file, err := store.root.OpenFile(poolSeal, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(seal)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := store.syncDir("."); err != nil {
		return err
	}
	if err := base.syncDir("."); err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(base.root.Name()))
	if err != nil {
		return err
	}
	return errors.Join(syncDirectory(parent), parent.Close())
}

func (store *store) load(create bool) (*state, error) {
	key, err := store.readFile(keyFile, 32)
	if errors.Is(err, os.ErrNotExist) {
		if err := store.checkUninitialized(false); err != nil {
			return nil, err
		}
		if !create {
			return emptyState(), nil
		}
		key = randBytes(32)
		err = store.replace(keyFile, key)
	}
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("invalid catalog key: %w", errors.Join(ErrOwnership, err))
	}
	store.key = key
	content, err := store.readFile(stateFile, 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		if err := store.checkUninitialized(true); err != nil {
			return nil, err
		}
		if !create {
			return emptyState(), nil
		}
		if err := store.save(emptyState()); err != nil {
			return nil, err
		}
		content, err = store.readFile(stateFile, 64<<20)
	}
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	var envelope signedState
	if err := decodeJSON(content, &envelope); err != nil {
		return nil, fmt.Errorf("invalid signed catalog: %w", err)
	}
	mac, err := hex.DecodeString(envelope.MAC)
	if err != nil || !hmac.Equal(mac, store.sign(envelope.Payload)) {
		return nil, errors.New("catalog integrity verification failed")
	}
	var record state
	if err := decodeJSON(envelope.Payload, &record); err != nil {
		return nil, fmt.Errorf("invalid catalog state: %w", err)
	}
	if err := record.validate(); err != nil {
		return nil, err
	}
	return &record, nil
}

func (store *store) prepareBacking(exclusive bool) error {
	for _, name := range backingDirectories {
		if err := store.root.Mkdir(name, 0700); err != nil && (exclusive || !errors.Is(err, os.ErrExist)) {
			return err
		}
		if err := store.syncDir(name); err != nil {
			return err
		}
	}
	return store.syncDir(".")
}

func emptyState() *state {
	return &state{SchemaVersion: 1, Instances: map[string]Instance{}, Activities: map[string]activity{}}
}

func (store *store) checkUninitialized(hasKey bool) error {
	entries, err := store.entries(".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != lockFile && !(hasKey && name == keyFile) && !(len(name) == 37 && name[:5] == ".tmp-" && validHex(name[5:], 16)) {
			return errors.New("catalog state is missing from a nonempty directory; refusing to reinitialize")
		}
	}
	return nil
}

func (state *state) validate() error {
	if state.PoolID != "" && !validHex(state.PoolID, 16) {
		return errors.New("invalid image pool identifier")
	}
	if state.SchemaVersion != 1 || state.Instances == nil || state.Activities == nil {
		return errors.New("unsupported or incomplete catalog state")
	}
	for id, instance := range state.Instances {
		if id != instance.InstanceID {
			return errors.New("instance ID and catalog key differ")
		}
		if err := validateInstance(instance); err != nil {
			return err
		}
		if err := validateInventory(instance); err != nil {
			return err
		}
		if err := state.checkDependencies(instance); err != nil {
			return err
		}
	}
	if _, exists := state.Instances[state.DefaultInstanceID]; state.DefaultInstanceID != "" && !exists {
		return errors.New("default ID does not identify an enrolled instance")
	}
	for id, activity := range state.Activities {
		if _, exists := state.Instances[id]; !exists || !validActivity(activity.Kind) || !validHex(activity.Token, 16) {
			return errors.New("invalid catalog activity")
		}
	}
	if pending := state.Pending; pending != nil {
		_, exists := state.Instances[pending.InstanceID]
		if !validHex(pending.InstanceID, 16) {
			return errors.New("invalid transaction ID")
		}
		switch pending.Kind {
		case "enroll":
			if exists || pending.Detached || !validHex(pending.StagingID, 16) || pending.Instance == nil || pending.Instance.InstanceID != pending.InstanceID {
				return errors.New("invalid enrollment transaction")
			}
			return errors.Join(validateInstance(*pending.Instance), validateInventory(*pending.Instance), state.checkDependencies(*pending.Instance))
		case "delete":
			if !exists || pending.Instance != nil || pending.StagingID != "" || state.deleteGuard(pending.InstanceID) != nil {
				return errors.New("invalid deletion transaction")
			}
		default:
			return errors.New("unknown catalog transaction")
		}
	}
	return nil
}

func (state *state) checkDependencies(instance Instance) error {
	for _, id := range instance.DependsOn {
		if _, exists := state.Instances[id]; !exists {
			return fmt.Errorf("backing dependency %s: %w", id, ErrNotFound)
		}
	}
	return nil
}

func validateInventory(instance Instance) error {
	for _, artifact := range instance.Artifacts {
		if artifact.Bytes <= 0 || artifact.FileID == "" || artifact.Modified.IsZero() {
			return errors.New("artifact is missing verified local identity")
		}
	}
	return nil
}

func (store *store) sign(content []byte) []byte {
	mac := hmac.New(sha256.New, store.key)
	_, _ = mac.Write([]byte("cloudos-systemcatalog-v1\x00"))
	_, _ = mac.Write(content)
	return mac.Sum(nil)
}

func (store *store) save(state *state) error {
	if err := state.validate(); err != nil {
		return err
	}
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	envelope, err := json.Marshal(signedState{Payload: content, MAC: hex.EncodeToString(store.sign(content))})
	if err != nil {
		return err
	}
	if len(envelope) > 64<<20 {
		return errors.New("catalog is too large")
	}
	return store.replace(stateFile, envelope)
}

func (store *store) replace(name string, content []byte) error {
	metadata := *store
	metadata.root = store.control
	store = &metadata
	temporary := ".tmp-" + newID()
	file, err := store.root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer store.root.Remove(temporary)
	_, writeErr := file.Write(content)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := store.root.Rename(temporary, name); err != nil {
		return err
	}
	return store.syncDir(".")
}

func decodeJSON(content []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after JSON document")
	}
	return nil
}

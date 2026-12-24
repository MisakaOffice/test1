package userdisk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const maxRecordBytes = 4096

var dataDir = filepath.Base(cachelayout.UserData)

type record struct {
	Protocol       int    `json:"protocol"`
	OwnerID        string `json:"owner_id"`
	WindowsSID     string `json:"windows_sid"`
	ID             string `json:"disk_id"`
	GPTDiskID      string `json:"gpt_disk_id"`
	GPTPartitionID string `json:"data_partuuid"`
	CapacityBytes  int64  `json:"capacity_bytes"`
}

func (entry record) fileName() string { return entry.ID + ".vhdx" }

func (entry record) status() Status {
	return Status{State: StateAvailable, ID: entry.ID, GPTDiskID: entry.GPTDiskID,
		GPTPartitionID: entry.GPTPartitionID, CapacityBytes: entry.CapacityBytes,
		RelativePath: dataDir + "/" + entry.OwnerID + "/" + entry.fileName()}
}

type storeOptions struct {
	fixture   bool
	freeSpace func(*os.File) (int64, error)
	build     func(context.Context, *os.File, record, bool) (*stagedFile, error)
}

type diskStore struct {
	root, registry, data *os.File
	rootMount, regMount  string
	options              storeOptions
}

func (manager Manager) operate(ctx context.Context, owner Owner, capacity int64, create bool) (Status, error) {
	return manager.runStore(ctx, owner, capacity, create, storeOptions{})
}

func (manager Manager) commitments(ctx context.Context) (int64, error) {
	return manager.storeCommitments(ctx, storeOptions{})
}

func (manager Manager) runStore(ctx context.Context, owner Owner, capacity int64, create bool, options storeOptions) (Status, error) {
	unavailable := Status{State: StateUnavailable}
	store, err := manager.openStore(create, options)
	if err != nil {
		return unavailable, err
	}
	defer store.close()
	entry, _, err := store.inspectOwner(ctx, owner.ID)
	if err != nil {
		return unavailable, err
	}
	if entry != (record{}) {
		if entry.WindowsSID != owner.WindowsSID {
			return unavailable, ErrInvalidOwner
		}
		if err := ctx.Err(); err != nil {
			return unavailable, err
		}
		return entry.status(), nil
	}
	if !create {
		if err := ctx.Err(); err != nil {
			return unavailable, err
		}
		return Status{State: StateNotCreated}, nil
	}
	if !validCapacity(capacity) {
		return unavailable, fmt.Errorf("disk capacity must be aligned to 1 MiB and between %d and %d bytes", MinCapacityBytes, MaxCapacityBytes)
	}
	status, err := store.create(ctx, owner, capacity, manager.ReserveBytes)
	if err != nil {
		return unavailable, err
	}
	return status, nil
}

func (manager Manager) storeCommitments(ctx context.Context, options storeOptions) (int64, error) {
	store, err := manager.openStore(false, options)
	if err != nil {
		return 0, err
	}
	defer store.close()
	return store.allCommitments(ctx, Owner{})
}

func (manager Manager) openStore(write bool, options storeOptions) (_ *diskStore, retErr error) {
	if filepath.Base(manager.Root) != filepath.Dir(cachelayout.UserData) || manager.Root == manager.RegistryRoot ||
		strings.HasPrefix(manager.RegistryRoot, manager.Root+"/") || strings.HasPrefix(manager.Root, manager.RegistryRoot+"/") {
		return nil, errors.New("personal disk root must be CloudOS and separate from the registry")
	}
	store := &diskStore{options: options}
	defer func() {
		if retErr != nil {
			store.close()
		}
	}()
	var err error
	store.registry, err = absoluteDirectory(manager.RegistryRoot)
	if err != nil {
		return nil, fmt.Errorf("open trusted personal disk registry: %w", err)
	}
	if err := privateFile(store.registry); err != nil {
		return nil, err
	}
	if err := lockRegistry(store.registry, write); err != nil {
		return nil, err
	}
	store.regMount, err = mountID(store.registry)
	if err != nil {
		return nil, err
	}
	store.root, err = absoluteDirectory(manager.Root)
	if err != nil {
		return nil, fmt.Errorf("open verified CloudOS cache directory: %w", err)
	}
	if err := privateFile(store.root); err != nil {
		return nil, err
	}
	store.rootMount, err = mountID(store.root)
	if err != nil {
		return nil, err
	}
	if !options.fixture {
		if err := store.verifyVolumes(manager.Root); err != nil {
			return nil, err
		}
	}
	store.data, err = cacheChild(store.root, dataDir, store.rootMount, options.fixture, false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return store, nil
}

func (store *diskStore) verifyVolumes(rootPath string) error {
	registry, err := filesystemInfo(store.registry)
	if err != nil {
		return err
	}
	cache, err := filesystemInfo(store.root)
	if err != nil {
		return err
	}
	if registry.Type != extMagic || store.regMount == store.rootMount || cache.Type != ntfsMagic && cache.Type != fuseMagic {
		return errors.New("personal disk registry must be on local ext4 and disk files on the separate NTFS cache")
	}
	_, _, registryFS, _, err := filesystemMount(store.regMount)
	if err != nil {
		return err
	}
	point, root, cacheFS, source, err := filesystemMount(store.rootMount)
	if err != nil {
		return err
	}
	if registryFS != "ext4" || point != filepath.Dir(rootPath) || root != "/" || !strings.HasPrefix(source, "/dev/") ||
		!(cache.Type == ntfsMagic && cacheFS == "ntfs3" || cache.Type == fuseMagic && cacheFS == "fuseblk") {
		return errors.New("personal disks require the verified whole local NTFS cache mount and ext4 registry")
	}
	parent, err := absoluteDirectory(filepath.Dir(rootPath))
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := requireMount(parent, store.rootMount); err != nil {
		return err
	}
	found, err := canonicalChild(parent, filepath.Dir(cachelayout.UserData))
	if err != nil || !found {
		return errors.Join(err, errors.New("cache has no canonical CloudOS directory"))
	}
	reopened, err := openAt(parent, filepath.Dir(cachelayout.UserData), openDirectory, 0)
	if err != nil {
		return err
	}
	defer reopened.Close()
	if err := samePinnedFile(store.root, reopened); err != nil {
		return err
	}
	if err := requireNTFSAttributes(parent); err != nil {
		return err
	}
	return requireNTFSAttributes(store.root)
}

func (store *diskStore) close() {
	for _, file := range []*os.File{store.data, store.root, store.registry} {
		if file != nil {
			file.Close()
		}
	}
}

func (store *diskStore) record(ownerID string) (record, error) {
	name := ownerID + ".json"
	found, err := canonicalChild(store.registry, name)
	if err != nil {
		return record{}, err
	}
	file, err := pinnedRegular(store.registry, name, store.regMount, false)
	if !found && errors.Is(err, fs.ErrNotExist) {
		return record{}, nil
	}
	if err != nil {
		return record{}, err
	}
	defer file.Close()
	if !found {
		return record{}, errors.New("personal disk registration appeared during inspection")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return record{}, err
	}
	var entry record
	if len(data) > maxRecordBytes || json.Unmarshal(data, &entry) != nil {
		return record{}, errors.New("invalid personal disk registration")
	}
	canonical, err := json.Marshal(entry)
	if err != nil || !bytes.Equal(canonical, bytes.TrimSpace(data)) || entry.Protocol != 1 || entry.OwnerID != ownerID ||
		!validOwner(Owner{ID: entry.OwnerID, WindowsSID: entry.WindowsSID}) || !validCapacity(entry.CapacityBytes) ||
		!validDiskUUID(entry.ID) || !validDiskUUID(entry.GPTDiskID) || !validDiskUUID(entry.GPTPartitionID) ||
		entry.ID == entry.GPTDiskID || entry.ID == entry.GPTPartitionID || entry.GPTDiskID == entry.GPTPartitionID {
		return record{}, errors.New("invalid or mismatched personal disk registration")
	}
	return entry, nil
}

func (store *diskStore) inspectOwner(ctx context.Context, ownerID string) (record, int64, error) {
	entry, err := store.record(ownerID)
	if err != nil {
		return record{}, 0, err
	}
	if store.data != nil {
		dir, err := cacheChild(store.data, ownerID, store.rootMount, store.options.fixture, false)
		if err == nil {
			defer dir.Close()
			return store.inspectOwnerFiles(ctx, dir, entry)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return record{}, 0, err
		}
	}
	if entry != (record{}) {
		return record{}, 0, errors.New("registered personal disk directory is missing")
	}
	return record{}, 0, nil
}

func (store *diskStore) inspectOwnerFiles(ctx context.Context, dir *os.File, entry record) (record, int64, error) {
	names, err := directoryNames(dir)
	if err != nil {
		return record{}, 0, err
	}
	if entry == (record{}) && len(names) == 0 {
		return record{}, 0, nil
	}
	if entry == (record{}) || len(names) != 1 || names[0] != entry.fileName() {
		return record{}, 0, errors.New("missing or unexpected personal disk files; out-of-band review required")
	}
	file, err := pinnedRegular(dir, entry.fileName(), store.rootMount, !store.options.fixture)
	if err != nil {
		return record{}, 0, err
	}
	defer file.Close()
	if !store.options.fixture {
		if err := checkHostFileACL(file); err != nil {
			return record{}, 0, err
		}
	}
	remaining, err := verifyImage(ctx, file, entry)
	if err != nil {
		return record{}, 0, err
	}
	return entry, remaining, nil
}

func (store *diskStore) allCommitments(ctx context.Context, newOwner Owner) (int64, error) {
	names, err := directoryNames(store.registry)
	if err != nil {
		return 0, err
	}
	owners := make(map[string]bool, len(names))
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !validOwnerID(id) {
			return 0, fmt.Errorf("unexpected personal disk registry entry %q", name)
		}
		owners[id] = true
	}
	if store.data != nil {
		names, err := directoryNames(store.data)
		if err != nil {
			return 0, err
		}
		for _, name := range names {
			id, suffix, _ := strings.Cut(name, ".")
			if (suffix == "ext4" || suffix == "vhdx") && cachelayout.ValidID(id) && strings.Trim(id, "0") != "" {
				file, err := pinnedRegular(store.data, name, store.rootMount, !store.options.fixture)
				if err != nil {
					return 0, err
				}
				if err := file.Close(); err != nil {
					return 0, err
				}
				continue
			}
			if !validOwnerID(name) {
				return 0, fmt.Errorf("invalid owner directory %q", name)
			}
			if _, known := owners[name]; !known {
				owners[name] = false
			}
		}
	}
	used := make(map[string]bool)
	var total int64
	for id, registered := range owners {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		entry, remaining, err := store.inspectOwner(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("inspect personal disk for %q: %w", id, err)
		}
		if !registered && entry == (record{}) {
			continue
		}
		if !registered || entry == (record{}) {
			return 0, errors.New("personal disk registration changed during inspection")
		}
		if newOwner != (Owner{}) && entry.WindowsSID == newOwner.WindowsSID {
			return 0, fmt.Errorf("Windows SID already has a different personal disk owner: %w", ErrInvalidOwner)
		}
		for _, identity := range []string{entry.WindowsSID, entry.ID, entry.GPTDiskID, entry.GPTPartitionID} {
			if used[identity] {
				return 0, errors.New("duplicate personal disk identity")
			}
			used[identity] = true
		}
		if remaining < 0 || remaining > math.MaxInt64-total {
			return 0, errors.New("invalid personal disk growth commitments")
		}
		total += remaining
	}
	return total, ctx.Err()
}

func (store *diskStore) create(ctx context.Context, owner Owner, capacity, reserve int64) (_ Status, retErr error) {
	growth, err := store.allCommitments(ctx, owner)
	if err != nil {
		return Status{}, err
	}
	freeSpace := store.options.freeSpace
	if freeSpace == nil {
		freeSpace = physicalFree
	}
	free, err := freeSpace(store.root)
	if err != nil {
		return Status{}, err
	}
	if err := checkBudget(free, reserve, growth, creationBudget(capacity), capacity); err != nil {
		return Status{}, err
	}
	entry := record{Protocol: 1, OwnerID: owner.ID, WindowsSID: owner.WindowsSID, CapacityBytes: capacity}
	for _, id := range []*string{&entry.ID, &entry.GPTDiskID, &entry.GPTPartitionID} {
		value, err := vhdx.NewGUID()
		if err != nil {
			return Status{}, err
		}
		*id = lowerGUID(value)
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	if store.data == nil {
		store.data, err = cacheChild(store.root, dataDir, store.rootMount, store.options.fixture, true)
		if err != nil {
			return Status{}, err
		}
	}
	ownerDir, err := cacheChild(store.data, owner.ID, store.rootMount, store.options.fixture, true)
	if err != nil {
		return Status{}, err
	}
	defer ownerDir.Close()
	build := store.options.build
	if build == nil {
		build = buildImage
	}
	image, err := build(ctx, ownerDir, entry, store.options.fixture)
	if err != nil {
		return Status{}, err
	}
	defer func() { retErr = errors.Join(retErr, image.cleanup()) }()
	remaining, err := verifyImage(ctx, image.File, entry)
	if err != nil {
		return Status{}, err
	}
	if err := image.Sync(); err != nil {
		return Status{}, err
	}
	free, err = freeSpace(store.root)
	if err != nil {
		return Status{}, err
	}
	if err := checkBudget(free, reserve, growth, remaining, capacity); err != nil {
		return Status{}, err
	}
	registration, err := stage(store.registry, ".json")
	if err != nil {
		return Status{}, err
	}
	defer func() { retErr = errors.Join(retErr, registration.cleanup()) }()
	data, err := json.Marshal(entry)
	if err != nil {
		return Status{}, err
	}
	if _, err = registration.Write(append(data, '\n')); err != nil {
		return Status{}, err
	}
	if err := registration.Sync(); err != nil {
		return Status{}, err
	}
	if err := store.checkPlacement(ownerDir); err != nil {
		return Status{}, err
	}
	names, err := directoryNames(ownerDir)
	if err != nil {
		return Status{}, err
	}
	if len(names) != 1 || names[0] != image.name {
		return Status{}, errors.New("another file appeared in the personal disk directory")
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	var committed bool
	installed, err := image.publish(entry.fileName())
	if installed {
		defer func() {
			if !committed {
				retErr = errors.Join(retErr, image.unlink(entry.fileName()), ownerDir.Sync())
			}
		}()
	}
	if err != nil {
		return Status{}, err
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	committed, err = registration.publish(owner.ID + ".json")
	if err != nil {
		return Status{}, err
	}
	return entry.status(), nil
}

func (store *diskStore) checkPlacement(ownerDir *os.File) error {
	data, err := cacheChild(store.root, dataDir, store.rootMount, store.options.fixture, false)
	if err != nil {
		return err
	}
	defer data.Close()
	if err := samePinnedFile(store.data, data); err != nil {
		return err
	}
	owner, err := cacheChild(data, ownerDir.Name(), store.rootMount, store.options.fixture, false)
	if err != nil {
		return err
	}
	defer owner.Close()
	return samePinnedFile(ownerDir, owner)
}

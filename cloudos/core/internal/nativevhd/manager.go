package nativevhd

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

const DefaultReserveBytes uint64 = 16 << 30

var (
	ErrBusy            = errors.New("native VHDX boot cache is busy")
	ErrNotCached       = errors.New("native VHDX version is not cached")
	ErrNotActive       = errors.New("native VHDX selection is not active")
	ErrRecoveryPending = errors.New("native VHDX transaction needs offline recovery")
	ErrLegacyLayout    = errors.New("legacy native VHDX cache layout; offline migration is required before use")
	ErrCapacity        = errors.New("insufficient native VHDX cache space")
	identifier         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type Manager struct {
	Root               string
	ReserveBytes       uint64
	OtherReservedBytes uint64
}

type Selection struct {
	SystemID string `json:"system_id"`
	Version  string `json:"version"`
	Role     string `json:"role"`
}

func (selection Selection) BaseKey() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(selection.SystemID+"\x00"+selection.Version)))
}

func (selection Selection) valid() bool {
	return identifier.MatchString(selection.SystemID) && identifier.MatchString(selection.Version) &&
		!strings.HasSuffix(selection.SystemID, ".") && !strings.HasSuffix(selection.Version, ".") &&
		(selection.Role == "guest" || selection.Role == "user" || selection.Role == "admin")
}

type Status struct {
	Selection          Selection  `json:"selection"`
	Current            *Selection `json:"current"`
	Cached             bool       `json:"cached"`
	Prepared           bool       `json:"prepared"`
	Active             bool       `json:"active"`
	Verified           bool       `json:"verified"`
	BaseKey            string     `json:"base_key,omitempty"`
	BasePath           string     `json:"base_path,omitempty"`
	BaseSHA256         string     `json:"base_sha256,omitempty"`
	BaseBytes          uint64     `json:"base_bytes,omitempty"`
	VirtualSize        uint64     `json:"virtual_size,omitempty"`
	WorkingGrowthBytes uint64     `json:"working_growth_bytes,omitempty"`
	BlankPath          string     `json:"blank_path,omitempty"`
	ChildPath          string     `json:"child_path,omitempty"`
	ActivePath         string     `json:"active_path"`
	RecoveryPath       string     `json:"recovery_path,omitempty"`
}

type Budget struct {
	FreeBytes          uint64 `json:"free_bytes"`
	ReserveBytes       uint64 `json:"reserve_bytes"`
	OtherReservedBytes uint64 `json:"other_reserved_bytes"`
	ActiveGrowthBytes  uint64 `json:"active_growth_bytes"`
	AvailableBytes     uint64 `json:"available_bytes"`
	ShortfallBytes     uint64 `json:"shortfall_bytes"`
}

type CapacityError struct {
	RequiredBytes  uint64
	AvailableBytes uint64
}

func (err *CapacityError) Error() string {
	return fmt.Sprintf("%s: need %d bytes including reserves, have %d bytes free", ErrCapacity, err.RequiredBytes, err.AvailableBytes)
}

func (err *CapacityError) Unwrap() error { return ErrCapacity }

func (manager Manager) Status(ctx context.Context, selection Selection) (Status, error) {
	return manager.status(ctx, selection, false)
}

func (manager Manager) Verify(ctx context.Context, selection Selection) (Status, error) {
	return manager.status(ctx, selection, true)
}

func (manager Manager) status(ctx context.Context, selection Selection, verify bool) (Status, error) {
	if selection != (Selection{}) && !selection.valid() {
		return Status{}, errors.New("invalid system ID, version, or role")
	}
	cache, err := manager.open(ctx, false)
	if err != nil {
		return Status{}, err
	}
	defer cache.close()
	cache.fullVerification = verify
	if err := cache.requireNoJournal(); err != nil {
		return Status{}, err
	}
	current, info, err := cache.current(ctx)
	if err != nil {
		return Status{}, err
	}
	return cache.status(ctx, selection, current, info)
}

func (manager Manager) CurrentSelection(ctx context.Context) (*Selection, error) {
	cache, err := manager.openBoot(ctx, false, false)
	if err != nil {
		return nil, err
	}
	defer cache.close()
	if err := cache.requireNoJournal(); err != nil {
		return nil, err
	}
	return cache.readCurrent()
}

func (manager Manager) Budget(ctx context.Context) (Budget, error) {
	cache, err := manager.open(ctx, false)
	if err != nil {
		return Budget{}, err
	}
	defer cache.close()
	if err := cache.requireNoJournal(); err != nil {
		return Budget{}, err
	}
	_, info, err := cache.current(ctx)
	if err != nil {
		return Budget{}, err
	}
	return cache.budget(cache.growth(info))
}

func (manager Manager) Prepare(ctx context.Context, selection Selection, sourcePath string) (Status, error) {
	return manager.change(ctx, selection, sourcePath, false, true)
}

func (manager Manager) Select(ctx context.Context, selection Selection) (Status, error) {
	return manager.change(ctx, selection, "", false, false)
}

func (manager Manager) Reset(ctx context.Context, selection Selection) (Status, error) {
	return manager.change(ctx, selection, "", true, false)
}

func (manager Manager) Recover(ctx context.Context) (Status, error) {
	cache, err := manager.open(ctx, true)
	if err != nil {
		return Status{}, err
	}
	defer cache.close()
	pending, err := cache.recover(ctx)
	if err != nil {
		return Status{}, err
	}
	current, child, err := cache.current(ctx)
	if err != nil {
		return Status{}, err
	}
	status, err := cache.status(ctx, Selection{}, current, child)
	if pending != nil && pending.replacesCurrent() {
		status.RecoveryPath = cache.bootPath(pending.preserved())
	}
	return status, err
}

func (manager Manager) change(ctx context.Context, selection Selection, source string, reset, importIfMissing bool) (Status, error) {
	if !selection.valid() {
		return Status{}, errors.New("invalid system ID, version, or role")
	}
	cache, err := manager.open(ctx, true)
	if err != nil {
		return Status{}, err
	}
	defer cache.close()
	pending, err := cache.recover(ctx)
	if err != nil {
		return Status{}, err
	}
	current, previous, err := cache.current(ctx)
	if err != nil {
		return Status{}, err
	}
	isActive := current != nil && *current == selection
	if reset && !isActive {
		return Status{}, ErrNotActive
	}
	if reset && pending != nil && pending.Reset && pending.To == selection {
		status, err := cache.status(ctx, selection, current, previous)
		status.RecoveryPath = cache.bootPath(pending.preserved())
		return status, err
	}
	base, err := cache.loadBase(ctx, selection)
	if errors.Is(err, ErrNotCached) && importIfMissing && source != "" {
		if err := cache.noOrphans(selection); err != nil {
			return Status{}, err
		}
		base, err = cache.importBase(ctx, selection, source, cache.growth(previous))
	}
	if err != nil {
		return Status{}, err
	}
	if isActive && !reset {
		if err := cache.need(cache.growth(previous)); err != nil {
			return Status{}, err
		}
		status, err := cache.status(ctx, selection, current, previous)
		if pending != nil && pending.Reset && pending.To == selection {
			status.RecoveryPath = cache.bootPath(pending.preserved())
		}
		return status, err
	}
	return cache.activate(ctx, selection, current, previous, base, reset)
}

func (cache *store) status(ctx context.Context, selection Selection, current *Selection, currentInfo *childImage) (Status, error) {
	if selection == (Selection{}) && current != nil {
		selection = *current
	}
	status := Status{Selection: selection, Current: current, ActivePath: cache.bootPath(activeName)}
	if selection == (Selection{}) {
		return status, nil
	}
	status.BaseKey = selection.BaseKey()
	base, err := cache.loadBase(ctx, selection)
	if errors.Is(err, ErrNotCached) {
		if err := cache.noOrphans(selection); err != nil {
			return Status{}, err
		}
		return status, nil
	}
	if err != nil {
		return Status{}, err
	}
	status.Cached, status.BasePath, status.BaseSHA256 = true, base.path, base.digest
	status.VirtualSize, status.BaseBytes = base.info.VirtualDiskSize, uint64(base.info.FileSize)
	status.WorkingGrowthBytes = childSpace(base.info.VirtualDiskSize, base.info.LogicalSectorSize, workingBlockSize)
	if exists, err := present(cache.boot, blankName(selection)); err != nil {
		return Status{}, err
	} else if exists {
		if _, err := cache.blank(ctx, selection, base, false); err != nil {
			return Status{}, err
		}
		status.BlankPath = cache.bootPath(blankName(selection))
	}
	status.Active = current != nil && *current == selection
	if status.Active {
		status.Prepared, status.ChildPath = true, status.ActivePath
		status.WorkingGrowthBytes = cache.growth(currentInfo)
	} else if exists, err := present(cache.boot, parkedName(selection)); err != nil {
		return Status{}, err
	} else if exists {
		child, err := cache.verifyChild(selection, base, parkedName(selection), 1)
		if err != nil {
			return Status{}, err
		}
		if err := cache.checkChildAllocation(ctx, parkedName(selection), child, 1); err != nil {
			return Status{}, err
		}
		status.Prepared, status.ChildPath = true, cache.bootPath(parkedName(selection))
		status.WorkingGrowthBytes = cache.growth(child)
	}
	if status.Prepared && status.BlankPath == "" {
		return Status{}, errors.New("prepared selection has no verified blank template")
	}
	status.Verified = cache.fullVerification && status.Prepared
	return status, ctx.Err()
}

func (cache *store) noOrphans(selection Selection) error {
	for _, name := range []string{blankName(selection), parkedName(selection)} {
		if exists, err := present(cache.boot, name); err != nil || exists {
			return errors.Join(err, errors.New("system VHDX child exists without its immutable base"))
		}
	}
	return nil
}

func (cache *store) budget(growth uint64) (Budget, error) {
	free, err := freeSpace(cache.root)
	if err != nil {
		return Budget{}, fmt.Errorf("query workspace capacity: %w", err)
	}
	reserve := cache.manager.ReserveBytes
	if reserve == 0 {
		reserve = DefaultReserveBytes
	}
	budget := Budget{FreeBytes: free, ReserveBytes: reserve, OtherReservedBytes: cache.manager.OtherReservedBytes, ActiveGrowthBytes: growth}
	for _, deduction := range []uint64{budget.ReserveBytes, budget.OtherReservedBytes, growth} {
		covered := min(free, deduction)
		budget.ShortfallBytes += min(math.MaxUint64-budget.ShortfallBytes, deduction-covered)
		free -= covered
	}
	budget.AvailableBytes = free
	return budget, nil
}

func (cache *store) need(required uint64) error {
	budget, err := cache.budget(required)
	if err != nil {
		return err
	}
	if budget.ShortfallBytes != 0 {
		return &CapacityError{RequiredBytes: budget.FreeBytes + min(math.MaxUint64-budget.FreeBytes, budget.ShortfallBytes), AvailableBytes: budget.FreeBytes}
	}
	return nil
}

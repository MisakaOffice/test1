package userdisk

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	mib              = 1 << 20
	MinCapacityBytes = 64 * mib
	MaxCapacityBytes = 1 << 40
)

var (
	ErrInvalidOwner = errors.New("invalid personal disk owner or Windows SID")
	ErrBusy         = errors.New("personal disk store is busy")
	ErrQuota        = errors.New("insufficient personal disk space")
	ErrUnsupported  = errors.New("the personal disk store requires Linux")
	ownerPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	sidPattern      = regexp.MustCompile(`^S-1-5-21(-[1-9][0-9]{0,9}){4}$`)
)

type Manager struct {
	Root         string
	RegistryRoot string
	ReserveBytes int64
}

type Owner struct {
	ID         string
	WindowsSID string
}

type State string

const (
	StateNotCreated  State = "not-created"
	StateAvailable   State = "available"
	StateUnavailable State = "unavailable"
)

type Status struct {
	State          State  `json:"state"`
	ID             string `json:"disk_id,omitempty"`
	GPTDiskID      string `json:"gpt_disk_id,omitempty"`
	GPTPartitionID string `json:"data_partuuid,omitempty"`
	CapacityBytes  int64  `json:"capacity_bytes,omitempty"`
	RelativePath   string `json:"relative_path,omitempty"`
}

type QuotaError struct {
	RequestedBytes int64
	RequiredBytes  int64
	AvailableBytes int64
}

func (err *QuotaError) Error() string {
	return fmt.Sprintf("%s: %d host bytes available after commitments, %d needed for a %d-byte disk",
		ErrQuota, err.AvailableBytes, err.RequiredBytes, err.RequestedBytes)
}

func (err *QuotaError) Unwrap() error { return ErrQuota }

func (manager Manager) Status(ctx context.Context, owner Owner) (Status, error) {
	return manager.run(ctx, owner, 0, false)
}

func (manager Manager) Create(ctx context.Context, owner Owner, capacityBytes int64) (Status, error) {
	return manager.run(ctx, owner, capacityBytes, true)
}

func (manager Manager) Commitments(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return manager.commitments(ctx)
}

func (manager Manager) run(ctx context.Context, owner Owner, capacity int64, create bool) (Status, error) {
	if !validOwner(owner) {
		return Status{State: StateUnavailable}, ErrInvalidOwner
	}
	if err := ctx.Err(); err != nil {
		return Status{State: StateUnavailable}, err
	}
	if create && manager.ReserveBytes <= 0 {
		return Status{State: StateUnavailable}, errors.New("personal disk system reserve must be positive")
	}
	return manager.operate(ctx, owner, capacity, create)
}

func validOwner(owner Owner) bool {
	if !validOwnerID(owner.ID) || !sidPattern.MatchString(owner.WindowsSID) {
		return false
	}
	for _, number := range strings.Split(owner.WindowsSID, "-")[4:] {
		if _, err := strconv.ParseUint(number, 10, 32); err != nil {
			return false
		}
	}
	return true
}

func validOwnerID(id string) bool {
	if !ownerPattern.MatchString(id) {
		return false
	}
	switch id {
	case "con", "prn", "aux", "nul", "com0", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt0", "lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return false
	}
	return true
}

func lowerGUID(guid vhdx.GUID) string { return strings.ToLower(guid.String()) }

func validDiskUUID(value string) bool {
	guid, err := vhdx.ParseGUID(value)
	return err == nil && lowerGUID(guid) == value && guid[7]>>4 == 4 && guid[8]&0xc0 == 0x80
}

func validCapacity(capacity int64) bool {
	return capacity >= MinCapacityBytes && capacity <= MaxCapacityBytes && capacity%mib == 0
}

func checkBudget(free, reserve, commitments, required, capacity int64) error {
	available := max(free-reserve, 0)
	available = max(available-commitments, 0)
	if available < required {
		return &QuotaError{RequestedBytes: capacity, RequiredBytes: required, AvailableBytes: available}
	}
	return nil
}

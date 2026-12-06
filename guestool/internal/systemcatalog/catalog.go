package systemcatalog

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const DefaultDir = "/var/lib/cloudos-systemcatalog"

var (
	ErrNotFound   = errors.New("system instance not found")
	ErrBusy       = errors.New("system catalog or instance is busy")
	ErrDraft      = errors.New("instance has a draft; handle it before deleting")
	ErrReferenced = errors.New("instance backing is referenced by another instance")
	ErrOwnership  = errors.New("cannot establish exclusive ownership of managed backing")
)

type Catalog struct {
	Dir        string
	BackingDir string
}

type Role string

const (
	RoleV0         Role = "v0"
	RoleV1         Role = "v1"
	RoleDraft      Role = "draft"
	RoleActive     Role = "active"
	RoleBootConfig Role = "boot-config"
	RoleReceipt    Role = "receipt"
)

type Artifact struct {
	Role     Role      `json:"role"`
	Name     string    `json:"name"`
	SHA256   string    `json:"sha256"`
	Bytes    int64     `json:"bytes"`
	FileID   string    `json:"fileId"`
	Modified time.Time `json:"modified"`
}

type Enrollment struct {
	DefaultSlot string
	StagingID   string
	Name        string
	OSType      string
	Version     string
	LineageID   string
	V1Revision  uint64
	Artifacts   []Artifact
	DependsOn   []string
}

type Instance struct {
	DefaultSlot string     `json:"defaultSlot,omitempty"`
	InstanceID  string     `json:"instanceId"`
	Name        string     `json:"name"`
	OSType      string     `json:"osType"`
	Version     string     `json:"version"`
	LineageID   string     `json:"lineageId"`
	V0SHA256    string     `json:"v0Sha256"`
	V1Revision  uint64     `json:"v1Revision,omitempty"`
	Artifacts   []Artifact `json:"artifacts"`
	DependsOn   []string   `json:"dependsOn,omitempty"`
}

type System struct {
	Instance
	Bootable     bool         `json:"bootable"`
	BootReason   string       `json:"bootReason"`
	Busy         bool         `json:"busy"`
	Activity     ActivityKind `json:"activity,omitempty"`
	CanDelete    bool         `json:"canDelete"`
	DeleteReason string       `json:"deleteReason"`
}

type Operation struct {
	Kind       string `json:"kind"`
	InstanceID string `json:"instanceId"`
}

type Snapshot struct {
	SchemaVersion     int        `json:"schemaVersion"`
	DefaultInstanceID string     `json:"defaultInstanceId"`
	Systems           []System   `json:"systems"`
	PendingOperation  *Operation `json:"pendingOperation,omitempty"`
}

type ActivityKind string

const (
	ActivityImport      ActivityKind = "import"
	ActivityExport      ActivityKind = "export"
	ActivityTransfer    ActivityKind = "transfer"
	ActivityRunning     ActivityKind = "running"
	ActivityPendingBoot ActivityKind = "pending-boot"
	ActivityUpdate      ActivityKind = "update"
)

func (catalog Catalog) List() (Snapshot, error) {
	view := Snapshot{SchemaVersion: 1, Systems: []System{}}
	err := catalog.withStore(false, false, func(store *store, state *state) error {
		view.DefaultInstanceID = state.DefaultInstanceID
		if state.Pending != nil {
			view.PendingOperation = &state.Pending.Operation
		}
		for id, instance := range state.Instances {
			if state.Pending != nil && state.Pending.InstanceID == id {
				if view.DefaultInstanceID == id {
					view.DefaultInstanceID = ""
				}
				continue
			}
			activity := state.Activities[id]
			system := System{Instance: instance, Activity: activity.Kind, Busy: activity.Kind != "", BootReason: "native boot is not verified for catalog-managed instances"}
			backingErr := store.checkArtifacts(instanceDir(id), instance, checkLayout)
			if backingErr != nil {
				system.BootReason = "managed backing is missing or its ownership cannot be established"
			}
			if err := state.deleteGuard(id); err != nil {
				system.DeleteReason = err.Error()
			} else if backingErr != nil {
				system.DeleteReason = backingErr.Error()
			} else if state.Pending != nil {
				system.DeleteReason = "a catalog transaction must be recovered first"
			} else {
				system.CanDelete = true
			}
			view.Systems = append(view.Systems, system)
		}
		return nil
	})
	sort.Slice(view.Systems, func(left, right int) bool {
		return view.Systems[left].InstanceID < view.Systems[right].InstanceID
	})
	return view, err
}

func (catalog Catalog) Inventory() (Snapshot, error) {
	view := Snapshot{SchemaVersion: 1, Systems: []System{}}
	err := catalog.withControl(false, false, func(_ *store, state *state) error {
		view.DefaultInstanceID = state.DefaultInstanceID
		if state.Pending != nil {
			view.PendingOperation = &state.Pending.Operation
			if view.DefaultInstanceID == state.Pending.InstanceID {
				view.DefaultInstanceID = ""
			}
		}
		for id, instance := range state.Instances {
			if state.Pending != nil && state.Pending.InstanceID == id {
				continue
			}
			instance.Artifacts = nil
			active := state.Activities[id]
			view.Systems = append(view.Systems, System{
				Instance: instance, Busy: active.Kind != "", Activity: active.Kind,
				BootReason: "image backing was not checked", DeleteReason: "image backing was not checked",
			})
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrBusy):
			return view, ErrBusy
		case errors.Is(err, ErrOwnership):
			return view, ErrOwnership
		default:
			return view, errors.New("cannot verify the signed system catalog")
		}
	}
	sort.Slice(view.Systems, func(left, right int) bool {
		return view.Systems[left].InstanceID < view.Systems[right].InstanceID
	})
	return view, nil
}

func (catalog Catalog) CreateStaging() (id, directory string, err error) {
	id, directory, _, err = catalog.createStaging()
	return id, directory, err
}

func (catalog Catalog) createStaging() (id, directory string, identity os.FileInfo, err error) {
	err = catalog.withStore(true, true, func(store *store, state *state) error {
		if err := store.resumeBeforeMutation(state); err != nil {
			return err
		}
		id = newID()
		stage := filepath.Join("incoming", id)
		if err := store.root.Mkdir(stage, 0700); err != nil {
			return err
		}
		if err := store.syncDir("incoming"); err != nil {
			return errors.Join(err, store.root.Remove(stage))
		}
		identity, err = store.root.Lstat(stage)
		if err != nil {
			return err
		}
		directory = filepath.Join(store.root.Name(), stage)
		return nil
	})
	if err != nil {
		return "", "", nil, err
	}
	return id, directory, identity, nil
}

func (catalog Catalog) Enroll(request Enrollment) (Instance, error) {
	return catalog.enrollWithID(request, newID(), nil, nil)
}

func (catalog Catalog) enrollWithID(request Enrollment, id string, stageInfo os.FileInfo, originals map[string]os.FileInfo) (Instance, error) {
	var instance Instance
	if !validHex(request.StagingID, 16) {
		return instance, errors.New("invalid staging ID")
	}
	instance = Instance{
		DefaultSlot: request.DefaultSlot,
		InstanceID:  id, Name: strings.TrimSpace(request.Name), OSType: request.OSType,
		Version: request.Version, LineageID: request.LineageID, V1Revision: request.V1Revision,
		Artifacts: append([]Artifact(nil), request.Artifacts...),
		DependsOn: append([]string(nil), request.DependsOn...),
	}
	for index := range instance.Artifacts {
		artifact := &instance.Artifacts[index]
		artifact.Bytes = 0
		artifact.FileID = ""
		artifact.Modified = time.Time{}
		if artifact.Role == RoleV0 {
			instance.V0SHA256 = artifact.SHA256
		}
	}
	if err := validateInstance(instance); err != nil {
		return Instance{}, err
	}
	err := catalog.change(func(store *store, state *state) error {
		if _, exists := state.Instances[id]; exists {
			return fmt.Errorf("%w: instance ID already exists", ErrOwnership)
		}
		for _, path := range []string{instanceDir(id), filepath.Join("trash", id)} {
			if err := store.checkParents(path); err != nil {
				return err
			}
			if exists, err := store.exists(path); err != nil {
				return err
			} else if exists {
				return fmt.Errorf("%w: instance ID has existing backing", ErrOwnership)
			}
		}
		if err := state.checkDependencies(instance); err != nil {
			return err
		}
		for _, id := range instance.DependsOn {
			if err := store.checkArtifacts(instanceDir(id), state.Instances[id], checkLayout); err != nil {
				return err
			}
		}
		stage := filepath.Join("incoming", request.StagingID)
		if stageInfo != nil {
			if err := store.verifyStage(stage, stageInfo, originals); err != nil {
				return err
			}
		}
		if err := store.checkArtifacts(stage, instance, checkEnrollment); err != nil {
			return err
		}
		if err := store.syncDir(stage); err != nil {
			return err
		}
		state.Pending = &transaction{
			Operation: Operation{Kind: "enroll", InstanceID: instance.InstanceID},
			StagingID: request.StagingID, Instance: &instance,
		}
		if err := store.save(state); err != nil {
			return err
		}
		return store.finishEnrollment(state, state.Pending, checkLayout)
	})
	if err != nil {
		return Instance{}, err
	}
	return instance, nil
}

func (catalog Catalog) Rename(id, name string) error {
	name = strings.TrimSpace(name)
	if !validText(name) {
		return errors.New("invalid system name")
	}
	return catalog.edit(id, func(state *state, instance Instance) error {
		instance.Name = name
		state.Instances[id] = instance
		return nil
	})
}

func (catalog Catalog) SetDefault(id string) error {
	return catalog.edit(id, func(state *state, _ Instance) error {
		state.DefaultInstanceID = id
		return nil
	})
}

func (catalog Catalog) Delete(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	return catalog.withStore(true, false, func(store *store, state *state) error {
		if pending := state.Pending; pending != nil && pending.Kind == "delete" && pending.InstanceID == id {
			return store.recover(state)
		}
		if err := store.resumeBeforeMutation(state); err != nil {
			return err
		}
		instance, exists := state.Instances[id]
		if !exists {
			return ErrNotFound
		}
		if err := state.deleteGuard(id); err != nil {
			return err
		}
		if err := store.checkArtifacts(instanceDir(id), instance, checkContents); err != nil {
			return err
		}
		state.Pending = &transaction{Operation: Operation{Kind: "delete", InstanceID: id}}
		if err := store.save(state); err != nil {
			return err
		}
		return store.finishDelete(state, state.Pending, true)
	})
}

func (catalog Catalog) BeginActivity(id string, kind ActivityKind) (string, error) {
	if !validActivity(kind) {
		return "", errors.New("invalid activity kind")
	}
	token := newID()
	err := catalog.edit(id, func(state *state, _ Instance) error {
		if _, busy := state.Activities[id]; busy {
			return ErrBusy
		}
		state.Activities[id] = activity{Kind: kind, Token: token}
		return nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (catalog Catalog) EndActivity(id, token string) error {
	return catalog.edit(id, func(state *state, _ Instance) error {
		active, exists := state.Activities[id]
		if !exists || active.Token != token {
			return errors.New("activity token does not match the recorded activity")
		}
		delete(state.Activities, id)
		return nil
	})
}

func (catalog Catalog) Recover() error {
	err := catalog.withControl(true, false, func(locked *store, current *state) error {
		if current.Pending == nil {
			return nil
		}
		return catalog.withBacking(locked, current, true, false, func(store *store, state *state) error {
			return store.recover(state)
		})
	})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (catalog Catalog) change(change func(*store, *state) error) error {
	return catalog.withStore(true, false, func(store *store, state *state) error {
		if err := store.resumeBeforeMutation(state); err != nil {
			return err
		}
		return change(store, state)
	})
}

func (catalog Catalog) edit(id string, change func(*state, Instance) error) error {
	if err := checkID(id); err != nil {
		return err
	}
	return catalog.change(func(store *store, state *state) error {
		instance, exists := state.Instances[id]
		if !exists {
			return ErrNotFound
		}
		if err := change(state, instance); err != nil {
			return err
		}
		return store.save(state)
	})
}

func validActivity(kind ActivityKind) bool {
	switch kind {
	case ActivityImport, ActivityExport, ActivityTransfer, ActivityRunning, ActivityPendingBoot, ActivityUpdate:
		return true
	}
	return false
}

func validateInstance(instance Instance) error {
	if !validHex(instance.InstanceID, 16) || !validText(instance.Name) || !validText(instance.Version) || !validText(instance.LineageID) {
		return errors.New("instance requires valid ID, name, version and lineage ID")
	}
	if instance.OSType != "windows" && instance.OSType != "linux" {
		return errors.New("OS type must be windows or linux")
	}
	dependencies := make(map[string]bool)
	for _, id := range instance.DependsOn {
		if !validHex(id, 16) || id == instance.InstanceID || dependencies[id] {
			return errors.New("invalid or duplicate backing dependency")
		}
		dependencies[id] = true
	}
	roles := make(map[Role]bool)
	names := make(map[string]bool)
	for _, artifact := range instance.Artifacts {
		switch artifact.Role {
		case RoleV0, RoleV1, RoleDraft, RoleActive, RoleBootConfig, RoleReceipt:
		default:
			return fmt.Errorf("unknown artifact role %q", artifact.Role)
		}
		name := strings.ToLower(artifact.Name)
		if roles[artifact.Role] || names[name] || !validFilename(artifact.Name) || !validHex(artifact.SHA256, 32) || artifact.Bytes < 0 {
			return fmt.Errorf("invalid or duplicate artifact %q", artifact.Name)
		}
		roles[artifact.Role], names[name] = true, true
		if artifact.Role == RoleV0 && artifact.SHA256 != instance.V0SHA256 {
			return errors.New("V0 digest does not match the V0 artifact")
		}
	}
	if !roles[RoleV0] || roles[RoleV1] != (instance.V1Revision > 0) {
		return errors.New("verified V0 is required; V1 must have a positive revision if and only if present")
	}
	if instance.DefaultSlot != "" && instance.DefaultSlot != "V0" && (instance.DefaultSlot != "V1" || !roles[RoleV1]) {
		return errors.New("default slot is not present in the instance inventory")
	}
	return nil
}

func validFilename(name string) bool {
	if !fs.ValidPath(name) || !filepath.IsLocal(name) || len(name) > 96 || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return false
	}
	for _, character := range name {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("._-", character)) {
			return false
		}
	}
	return true
}

func validText(text string) bool {
	return text != "" && len(text) <= 256 && utf8.ValidString(text) && strings.TrimSpace(text) != "" && strings.IndexFunc(text, unicode.IsControl) < 0
}

func validHex(value string, bytes int) bool {
	if len(value) != bytes*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func checkID(id string) error {
	if !validHex(id, 16) {
		return errors.New("invalid instance ID: expected 32 lowercase hexadecimal characters")
	}
	return nil
}

func newID() string {
	return hex.EncodeToString(randBytes(16))
}

func randBytes(size int) []byte {
	bytes := make([]byte, size)
	_, _ = rand.Read(bytes)
	return bytes
}

func instanceDir(id string) string {
	return filepath.Join("instances", id)
}

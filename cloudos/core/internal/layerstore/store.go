package layerstore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	baseName          = "image.qcow2"
	initialVersion    = "initial"
	catalogName       = ".layerstore.json"
	maxCatalogSize    = 1 << 20
	maxLiteralVersion = 105
)

var (
	ErrBusy        = errors.New("layer store is locked by an offline operation")
	ErrNotPrepared = errors.New("role layer is not prepared")
	identifier     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type Request struct {
	SystemsDir, SystemID, Version, Role, NewVersion string
}

type State struct {
	SystemID string   `json:"system_id"`
	Versions []string `json:"versions"`
	Version  string   `json:"version"`
	Role     string   `json:"role"`
	Image    string   `json:"image"`
}

type catalog struct {
	Versions []string `json:"versions"`
}

type repository struct {
	root *os.Root
	qemu qemuRunner
}

func Run(ctx context.Context, operation string, request Request) (State, error) {
	return run(ctx, operation, request, execQEMU)
}

func run(ctx context.Context, operation string, request Request, qemu qemuRunner) (_ State, retErr error) {
	if request.Role == "" {
		request.Role = "guest"
	}
	if err := validateRequest(operation, request); err != nil {
		return State{}, err
	}
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	root, err := openSystem(request.SystemsDir, request.SystemID)
	if err != nil {
		return State{}, err
	}
	defer root.Close()
	repo := repository{root: root, qemu: qemu}
	readOnly := operation == "list" || operation == "inspect"
	unlock, err := lockStore(root, readOnly)
	if err != nil {
		return State{}, err
	}
	defer func() { retErr = errors.Join(retErr, unlock()) }()

	versions, err := repo.versions()
	if err != nil {
		return State{}, err
	}
	version := request.Version
	if version == "" {
		version = versions[len(versions)-1]
	}
	if !slices.Contains(versions, version) {
		return State{}, fmt.Errorf("unknown version %q", version)
	}
	state := State{SystemID: request.SystemID, Versions: versions, Version: version, Role: request.Role}
	size, err := repo.header(baseName, "", 0)
	if err != nil {
		return State{}, err
	}
	if readOnly {
		state, err = repo.read(ctx, operation, state, size)
		if err != nil {
			return State{}, err
		}
		return state, ctx.Err()
	}
	return repo.write(ctx, operation, state, request.NewVersion, size)
}

func validateRequest(operation string, request Request) error {
	if request.SystemsDir == "" || !validID(request.SystemID) || request.Version != "" && !validID(request.Version) {
		return errors.New("invalid systems directory, system ID, or version")
	}
	if request.Role != "guest" && request.Role != "user" && request.Role != "admin" {
		return fmt.Errorf("unknown layer role %q", request.Role)
	}
	switch operation {
	case "publish":
		if request.Role != "admin" || !validID(request.NewVersion) {
			return errors.New("publish requires the admin role and a new version ID")
		}
	case "list", "inspect", "prepare", "reset":
		if request.NewVersion != "" {
			return errors.New("new version is only valid for publish")
		}
	default:
		return fmt.Errorf("unknown layer operation %q", operation)
	}
	return nil
}

func validID(id string) bool {
	if !identifier.MatchString(id) || strings.HasSuffix(id, ".") {
		return false
	}
	stem, _, _ := strings.Cut(strings.ToUpper(id), ".")
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return false
	}
	return true
}

func versionStem(version string) string {
	if len(version) > maxLiteralVersion {
		return fmt.Sprintf("-%x", sha256.Sum256([]byte(version)))
	}
	return version
}

func versionImage(version string) string {
	return "v-" + versionStem(version) + ".qcow2"
}

func roleImages(version, role string) (active, restore string) {
	prefix := "r-" + versionStem(version) + "-" + role
	return prefix + ".qcow2", prefix + ".restore.qcow2"
}

func openSystem(systemsDir, id string) (*os.Root, error) {
	abs, err := filepath.Abs(systemsDir)
	if err != nil {
		return nil, fmt.Errorf("resolve systems directory: %w", err)
	}
	dir := filepath.Join(abs, id)
	for path := dir; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("open system directory: %w", err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("system path component %q is not a real directory", path)
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	return os.OpenRoot(dir)
}

func regular(root *os.Root, name string) (fs.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", name)
	}
	return info, nil
}

func openRegular(root *os.Root, name string) (*os.File, error) {
	before, err := regular(root, name)
	if err != nil {
		return nil, err
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, before) {
		file.Close()
		return nil, errors.Join(err, fmt.Errorf("%q changed while opening", name))
	}
	return file, nil
}

func (repo repository) versions() ([]string, error) {
	file, err := openRegular(repo.root, catalogName)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{initialVersion}, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxCatalogSize+1))
	if err != nil {
		return nil, err
	}
	var index catalog
	if len(data) > maxCatalogSize || json.Unmarshal(data, &index) != nil || len(index.Versions) < 2 || index.Versions[0] != initialVersion {
		return nil, errors.New("invalid layer store catalog")
	}
	seen := make(map[string]bool, len(index.Versions))
	for _, version := range index.Versions {
		key := strings.ToLower(version)
		if !validID(version) || seen[key] {
			return nil, fmt.Errorf("invalid or duplicate catalog version %q", version)
		}
		seen[key] = true
	}
	return index.Versions, nil
}

func (repo repository) read(ctx context.Context, operation string, state State, size uint64) (State, error) {
	if operation == "list" {
		for _, version := range state.Versions {
			if _, err := repo.header(versionImage(version), baseName, size); err != nil &&
				!(version == initialVersion && len(state.Versions) == 1 && errors.Is(err, fs.ErrNotExist)) {
				return State{}, err
			}
		}
		return state, nil
	}
	active, _ := roleImages(state.Version, state.Role)
	if _, err := regular(repo.root, active); errors.Is(err, fs.ErrNotExist) {
		return state, nil
	} else if err != nil {
		return State{}, err
	}
	if err := repo.activeChain(ctx, versionImage(state.Version), active, size); err != nil {
		return State{}, err
	}
	state.Image = active
	return state, nil
}

func (repo repository) activeChain(ctx context.Context, parent, active string, size uint64) error {
	if _, err := repo.header(parent, baseName, size); err != nil {
		return err
	}
	if _, err := repo.header(active, parent, size); err != nil {
		return err
	}
	return repo.check(ctx, baseName, parent, active)
}

func (repo repository) write(ctx context.Context, operation string, state State, newVersion string, size uint64) (_ State, retErr error) {
	tx := transaction{dir: repo.root}
	defer func() { retErr = errors.Join(retErr, tx.clean()) }()
	if operation == "publish" {
		if err := repo.publish(ctx, &tx, &state, newVersion, size); err != nil {
			return State{}, err
		}
	} else if err := repo.prepare(ctx, &tx, &state, size, operation == "reset"); err != nil {
		return State{}, err
	}
	tx.committed = true
	return state, nil
}

func (repo repository) prepare(ctx context.Context, tx *transaction, state *State, size uint64, replace bool) error {
	parent := versionImage(state.Version)
	active, restore := roleImages(state.Version, state.Role)
	_, parentErr := repo.header(parent, baseName, size)
	_, activeErr := regular(repo.root, active)
	if activeErr != nil && !errors.Is(activeErr, fs.ErrNotExist) {
		return activeErr
	}
	_, restoreErr := repo.header(restore, parent, size)
	if restoreErr != nil && !errors.Is(restoreErr, fs.ErrNotExist) {
		return restoreErr
	}
	if activeErr == nil {
		if _, err := repo.header(active, parent, size); err != nil {
			return err
		}
	}
	if parentErr != nil && !(state.Version == initialVersion && len(state.Versions) == 1 &&
		errors.Is(parentErr, fs.ErrNotExist) && errors.Is(activeErr, fs.ErrNotExist) && errors.Is(restoreErr, fs.ErrNotExist)) {
		return parentErr
	}
	checks := []string{baseName}
	if parentErr == nil {
		checks = append(checks, parent)
	}
	if activeErr == nil && !replace {
		checks = append(checks, active)
	}
	if restoreErr == nil {
		checks = append(checks, restore)
	}
	if err := repo.check(ctx, checks...); err != nil {
		return err
	}
	if parentErr != nil {
		if err := repo.newOverlay(ctx, tx, parent, baseName, size, false); err != nil {
			return err
		}
	}
	if restoreErr != nil {
		if err := repo.newOverlay(ctx, tx, restore, parent, size, false); err != nil {
			return err
		}
	}
	if activeErr != nil || replace {
		if err := repo.newOverlay(ctx, tx, active, parent, size, activeErr == nil); err != nil {
			return err
		}
	}
	state.Image = active
	return nil
}

func (repo repository) publish(ctx context.Context, tx *transaction, state *State, version string, size uint64) error {
	if slices.ContainsFunc(state.Versions, func(existing string) bool { return strings.EqualFold(existing, version) }) {
		return fmt.Errorf("version %q already exists", version)
	}
	admin, _ := roleImages(state.Version, "admin")
	if _, err := regular(repo.root, admin); errors.Is(err, fs.ErrNotExist) {
		return ErrNotPrepared
	} else if err != nil {
		return err
	}
	if err := repo.activeChain(ctx, versionImage(state.Version), admin, size); err != nil {
		return err
	}
	parent := versionImage(version)
	active, restore := roleImages(version, "admin")
	if err := assertAbsent(repo.root, parent); err != nil {
		return err
	}
	for _, role := range []string{"guest", "user", "admin"} {
		roleActive, roleRestore := roleImages(version, role)
		if err := assertAbsent(repo.root, roleActive); err != nil {
			return err
		}
		if err := assertAbsent(repo.root, roleRestore); err != nil {
			return err
		}
	}
	file, staged, err := tx.temp()
	if err != nil {
		return err
	}
	if err := copyImage(ctx, repo.root, admin, file); err != nil {
		return err
	}
	if _, err := repo.qemu(ctx, repo.root.Name(), "rebase", "-f", "qcow2", "-b", baseName, "-F", "qcow2", "--", staged); err != nil {
		return err
	}
	if err := repo.finishImage(ctx, tx, staged, parent, baseName, size, false); err != nil {
		return err
	}
	if err := repo.newOverlay(ctx, tx, restore, parent, size, false); err != nil {
		return err
	}
	if err := repo.newOverlay(ctx, tx, active, parent, size, false); err != nil {
		return err
	}
	versions := append(state.Versions, version)
	if err := tx.publishCatalog(ctx, versions); err != nil {
		return err
	}
	state.Versions, state.Version, state.Image = versions, version, active
	return nil
}

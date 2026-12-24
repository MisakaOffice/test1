package nativevhd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	bootDir    = "Boot"
	basesDir   = "Bases"
	activeName = "active.vhdx"
	lockName   = ".nativevhd.lock"
	layoutName = ".nativevhd-layout.json"
	bootLayout = 2
	maxJSON    = 4096
)

type store struct {
	manager           Manager
	root, boot, bases *os.Root
	lock              *os.File
	fullVerification  bool
	verified          map[string]baseImage
}

var errCrossVolume = errors.New("crosses a filesystem boundary")

func (manager Manager) openBoot(ctx context.Context, write, create bool) (_ *store, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(manager.Root) || filepath.Dir(filepath.Clean(manager.Root)) == filepath.Clean(manager.Root) {
		return nil, errors.New("native VHDX root must be an absolute workspace directory, not a volume root")
	}
	root, err := openLocalDirectory(manager.Root)
	if err != nil {
		return nil, err
	}
	cache := &store{root: root, manager: manager, fullVerification: write, verified: make(map[string]baseImage)}
	defer func() {
		if retErr != nil {
			cache.close()
		}
	}()
	cache.boot, err = subdirectory(root, bootDir, create)
	if !create && errors.Is(err, fs.ErrNotExist) {
		return cache, cache.checkEmptyBases()
	}
	if err != nil {
		return nil, err
	}
	if create {
		if exists, err := present(cache.boot, lockName); err != nil {
			return nil, err
		} else if !exists {
			if err := cache.checkEmptyBases(); err != nil {
				return nil, err
			}
		}
	}
	cache.lock, err = openCacheLock(cache.boot, write, create)
	if err != nil {
		return nil, err
	}
	if cache.lock == nil {
		cache.boot.Close()
		cache.boot = nil
		return cache, cache.checkEmptyBases()
	}
	hasLayout, err := cache.checkLayout()
	if err != nil {
		return nil, err
	}
	if !hasLayout {
		if !create {
			cache.lock.Close()
			cache.lock = nil
			cache.boot.Close()
			cache.boot = nil
		} else if err := writeJSON(cache.boot, layoutName, layoutRecord{Schema: bootLayout}, false); err != nil {
			return nil, err
		}
	}
	return cache, ctx.Err()
}

type layoutRecord struct {
	Schema int `json:"schema"`
}

func (cache *store) checkLayout() (bool, error) {
	var layout layoutRecord
	err := readJSON(cache.boot, layoutName, &layout)
	if err == nil {
		if layout.Schema != bootLayout {
			return false, ErrLegacyLayout
		}
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	file, err := cache.boot.Open(".")
	if err != nil {
		return false, err
	}
	names, err := file.Readdirnames(3)
	file.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	for _, name := range names {
		if name != lockName && name != layoutName+".tmp" {
			return false, ErrLegacyLayout
		}
	}
	return false, cache.checkEmptyBases()
}

func (cache *store) checkEmptyBases() error {
	dir, err := subdirectory(cache.root, basesDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return ErrLegacyLayout
	}
	return err
}

func (manager Manager) open(ctx context.Context, write bool) (*store, error) {
	return manager.openCache(ctx, write, write)
}

func (manager Manager) openCache(ctx context.Context, write, create bool) (*store, error) {
	cache, err := manager.openBoot(ctx, write, create)
	if err != nil || cache.boot == nil {
		return cache, err
	}
	cache.bases, err = subdirectory(cache.root, basesDir, create)
	if err != nil && (create || !errors.Is(err, fs.ErrNotExist)) {
		cache.close()
		return nil, err
	}
	return cache, nil
}

func (cache *store) close() {
	if cache.bases != nil {
		cache.bases.Close()
	}
	if cache.lock != nil {
		cache.lock.Close()
	}
	if cache.boot != nil {
		cache.boot.Close()
	}
	cache.root.Close()
}

func (cache *store) bootPath(name string) string {
	return filepath.Join(cache.root.Name(), bootDir, name)
}

func openLocalDirectory(path string) (*os.Root, error) {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		volume := filepath.VolumeName(path)
		if len(volume) != 2 || volume[1] != ':' || strings.Contains(path[len(volume):], ":") {
			return nil, errors.New("only direct local paths are allowed")
		}
	}
	var paths []string
	for current := path; ; current = filepath.Dir(current) {
		paths = append(paths, current)
		if filepath.Dir(current) == current {
			break
		}
	}
	for index := len(paths) - 1; index >= 0; index-- {
		current := paths[index]
		info, err := os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || !plain(info) {
			return nil, fmt.Errorf("%q is not a real local directory", current)
		}
		if index == len(paths)-1 {
			if err := requireLocalVolume(current); err != nil {
				return nil, err
			}
		}
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(canonical)
}

func subdirectory(parent *os.Root, name string, create bool) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if create && errors.Is(err, fs.ErrNotExist) {
		if err = parent.Mkdir(name, 0o755); err == nil {
			err = syncDirectory(parent)
		}
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !plain(info) {
		return nil, fmt.Errorf("%q is not a real cache directory", name)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if err := sameDirectory(parent, dir, info); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func sameDirectory(parent, dir *os.Root, before fs.FileInfo) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, before) {
		return fmt.Errorf("directory %q changed while opening", dir.Name())
	}
	return sameVolume(parent, file)
}

func present(dir *os.Root, name string) (bool, error) {
	if dir == nil {
		return false, nil
	}
	_, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

type fileProperties struct {
	links     uint64
	allocated uint64
	sparse    bool
}

func openRegular(dir *os.Root, name string, flags int, maxLinks uint64) (*os.File, fileProperties, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, fileProperties{}, err
	}
	if !before.Mode().IsRegular() || !plain(before) {
		return nil, fileProperties{}, fmt.Errorf("%q is not a plain regular file", name)
	}
	file, err := dir.OpenFile(name, flags, 0)
	if err != nil {
		return nil, fileProperties{}, err
	}
	props, err := regularProperties(dir, file, before, maxLinks)
	if err != nil {
		file.Close()
		return nil, fileProperties{}, err
	}
	return file, props, nil
}

func regularProperties(dir *os.Root, file *os.File, before fs.FileInfo, maxLinks uint64) (fileProperties, error) {
	info, err := file.Stat()
	if err != nil {
		return fileProperties{}, err
	}
	if !os.SameFile(info, before) || !info.Mode().IsRegular() || !plain(info) {
		return fileProperties{}, fmt.Errorf("file %q changed while opening", file.Name())
	}
	if err := sameVolume(dir, file); err != nil {
		return fileProperties{}, err
	}
	props, err := properties(file, info)
	if err == nil && (props.links == 0 || props.links > maxLinks) {
		err = fmt.Errorf("unexpected hard links on %q", file.Name())
	}
	return props, err
}

func openCacheLock(boot *os.Root, write, create bool) (*os.File, error) {
	file, _, err := openRegular(boot, lockName, os.O_RDONLY, 1)
	if errors.Is(err, fs.ErrNotExist) {
		dir, openErr := boot.Open(".")
		if openErr != nil {
			return nil, openErr
		}
		_, readErr := dir.Readdirnames(1)
		dir.Close()
		switch {
		case readErr == nil:
			file, _, err = openRegular(boot, lockName, os.O_RDONLY, 1)
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("nonempty Boot directory has no native VHDX lock file: %w", ErrLegacyLayout)
			}
		case !errors.Is(readErr, io.EOF):
			return nil, readErr
		case !create:
			return nil, nil
		default:
			created, createErr := boot.OpenFile(lockName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if createErr == nil {
				createErr = errors.Join(created.Sync(), created.Close(), syncDirectory(boot))
			}
			if createErr != nil && !errors.Is(createErr, fs.ErrExist) {
				return nil, createErr
			}
			file, _, err = openRegular(boot, lockName, os.O_RDONLY, 1)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := lockFile(file, write); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func possibleShortAlias(name string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	stem, _, _ := strings.Cut(name, ".")
	_, suffix, found := strings.Cut(stem, "~")
	if !found || len(stem) > 8 || suffix == "" {
		return false
	}
	_, err := strconv.ParseUint(suffix, 10, 32)
	return err == nil
}

func readJSON(dir *os.Root, name string, output any) error {
	file, _, err := openRegular(dir, name, os.O_RDONLY, 1)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxJSON+1))
	if err != nil {
		return err
	}
	if len(data) > maxJSON || json.Unmarshal(data, output) != nil {
		return fmt.Errorf("invalid cache metadata %q", name)
	}
	return nil
}

func writeJSON(dir *os.Root, name string, value any, replace bool) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > maxJSON {
		return errors.New("cache metadata exceeds size limit")
	}
	stage := name + ".tmp"
	if err := removeStage(dir, stage); err != nil {
		return err
	}
	file, err := dir.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer dir.Remove(stage)
	_, err = file.Write(data)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if exists, err := present(dir, name); err != nil {
		return err
	} else if exists && !replace {
		return fmt.Errorf("refusing to overwrite %q", name)
	}
	if err := dir.Rename(stage, name); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func removeStage(dir *os.Root, name string) error {
	file, _, err := openRegular(dir, name, os.O_RDONLY, 1)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := makeRemovable(dir, name); err != nil {
		return err
	}
	return dir.Remove(name)
}

type contextReader struct {
	ctx context.Context
	in  io.Reader
}

func (reader contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.in.Read(buffer)
}

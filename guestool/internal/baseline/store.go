package baseline

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

const CatalogName = "baseline-catalog.json"

type diskStore struct {
	root        *os.Root
	openRead    func(*os.Root) (*os.File, error)
	trustedFile func(fs.FileInfo) bool
	syncFile    func(*os.File) error
	replace     func(*os.Root, string, string) error
	syncDir     func(*os.Root) error
}

func (store *diskStore) read() ([]byte, error) {
	if err := store.syncDir(store.root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: baseline directory disappeared: %v", ErrInvalid, err)
		}
		return nil, fmt.Errorf("confirm baseline directory durability: %w", err)
	}
	info, err := store.root.Lstat(CatalogName)
	if err != nil {
		return nil, err
	}
	if !store.trustedFile(info) || info.Size() <= 0 || info.Size() > maxCatalog {
		return nil, ErrInvalid
	}
	file, err := store.openRead(store.root)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot open catalog: %v", ErrInvalid, err)
	}
	before, err := file.Stat()
	if err != nil || !store.sameSnapshot(info, before) {
		return nil, errors.Join(ErrInvalid, file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxCatalog+1))
	after, statErr := file.Stat()
	path, pathErr := store.root.Lstat(CatalogName)
	if err := errors.Join(readErr, statErr, pathErr, file.Close()); err != nil {
		return nil, fmt.Errorf("%w: cannot read stable catalog: %v", ErrInvalid, err)
	}
	if int64(len(data)) != info.Size() || !store.sameSnapshot(before, after) || !store.sameSnapshot(after, path) {
		return nil, ErrInvalid
	}
	return data, nil
}

func (store *diskStore) sameSnapshot(before, after fs.FileInfo) bool {
	return store.trustedFile(after) && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func (store *diskStore) write(data []byte) error {
	id, err := randomID()
	if err != nil {
		return err
	}
	name := ".baseline-" + id + ".tmp"
	file, err := store.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer store.root.Remove(name)
	if err := file.Chmod(0600); err != nil {
		return errors.Join(err, file.Close())
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(store.syncFile(file), file.Close()); err != nil {
		return err
	}
	if err := store.replace(store.root, name, CatalogName); err != nil {
		return err
	}
	return store.syncDir(store.root)
}

func syncDirectory(root *os.Root) error {
	file, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

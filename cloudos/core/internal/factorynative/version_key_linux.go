package factorynative

import (
	"crypto/rand"
	"errors"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
)

const versionKeyName = "baseline-catalog.key"

func versionCatalogKey(root *os.Root, initialize bool) ([32]byte, error) {
	var empty [32]byte
	file, err := root.OpenFile(versionKeyName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer file.Close()
		stat, err := file.Stat()
		if err != nil || !rootOwned(stat, false) || stat.Mode().Perm() != 0600 || stat.Size() != 32 {
			return empty, errors.New("invalid catalog key identity or mode")
		}
		raw, err := fileBound(file, 32)
		if err != nil || len(raw) != 32 {
			return empty, errors.New("invalid catalog key length")
		}
		key := [32]byte(raw)
		if key == empty || requireSnapshot(root, versionKeyName, stat) != nil {
			return empty, errors.New("invalid or replaced catalog key")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) || !initialize {
		return empty, err
	}
	if _, err := root.Lstat(baseline.CatalogName); !errors.Is(err, os.ErrNotExist) {
		return empty, errors.New("cannot create a new key over an existing or inaccessible catalog")
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return empty, err
	}
	file, err = root.OpenFile(versionKeyName, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return empty, err
	}
	if err := errors.Join(writeAll(file, key[:]), file.Sync(), file.Close()); err != nil {
		return empty, err
	}
	if err := syncFactoryDir(root); err != nil {
		return empty, err
	}
	readback, err := versionCatalogKey(root, false)
	if err != nil || readback != key {
		return empty, errors.New("catalog key readback failed")
	}
	return key, nil
}

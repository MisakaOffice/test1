package baseline

import (
	"encoding/json"
	"io/fs"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

func Open(root *os.Root, binding Binding, key [32]byte, systemID ...string) (*Engine, error) {
	if root == nil || !validField(binding.Installation) || !validField(binding.SealGeneration) || key == [32]byte{} {
		return nil, ErrInvalid
	}
	engine, err := openStore(root, key, systemID)
	if err != nil {
		return nil, err
	}
	engine.binding = binding
	return engine, nil
}

// OpenRebinding opens a catalog whose seal generation may no longer match the
// current seal, for example after an interrupted CompactBase changed the seal
// but not yet the catalog binding. Only the installation and the MAC are
// verified; the binding recorded in the catalog is returned so the caller can
// decide whether to Rebind.
func OpenRebinding(root *os.Root, installation string, key [32]byte, systemID string) (*Engine, Binding, error) {
	if root == nil || !validField(installation) || key == [32]byte{} {
		return nil, Binding{}, ErrInvalid
	}
	var system []string
	if systemID != "" {
		system = []string{systemID}
	}
	engine, err := openStore(root, key, system)
	if err != nil {
		return nil, Binding{}, err
	}
	data, err := engine.store.read()
	if err != nil {
		return nil, Binding{}, err
	}
	var record envelope
	if len(data) > maxCatalog || json.Unmarshal(data, &record) != nil || record.Catalog.Binding.Installation != installation || !validField(record.Catalog.Binding.SealGeneration) {
		return nil, Binding{}, ErrInvalid
	}
	engine.binding = record.Catalog.Binding
	if _, err := engine.Load(); err != nil {
		return nil, Binding{}, err
	}
	return engine, engine.binding, nil
}

func openStore(root *os.Root, key [32]byte, systemID []string) (*Engine, error) {
	var system string
	if len(systemID) > 1 || len(systemID) == 1 && !imagerelease.ValidSystemID(systemID[0]) {
		return nil, ErrInvalid
	}
	if len(systemID) == 1 {
		system = systemID[0]
	}
	info, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode() != os.ModeDir|0700 {
		return nil, ErrInvalid
	}
	store := &diskStore{
		root: root,
		openRead: func(root *os.Root) (*os.File, error) {
			return root.OpenFile(CatalogName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		},
		trustedFile: func(info fs.FileInfo) bool {
			file, ok := info.Sys().(*syscall.Stat_t)
			return ok && file.Uid == 0 && file.Dev == stat.Dev && file.Nlink == 1 && info.Mode() == 0600
		},
		syncFile: (*os.File).Sync,
		replace:  (*os.Root).Rename,
		syncDir:  syncDirectory,
	}
	return &Engine{store: store, key: key, systemID: system}, nil
}

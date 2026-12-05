package baseline

import (
	"io/fs"
	"os"
	"syscall"

	"clouddesktop/guestool/internal/imagerelease"
)

func Open(root *os.Root, binding Binding, key [32]byte, systemID ...string) (*Engine, error) {
	if root == nil || !validField(binding.Installation) || !validField(binding.SealGeneration) || key == [32]byte{} {
		return nil, ErrInvalid
	}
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
	return &Engine{store: store, binding: binding, key: key, systemID: system}, nil
}

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lanservice"
	"clouddesktop/cloudos/core/internal/linuximage"
	"clouddesktop/cloudos/core/internal/linuxlan"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

type linuxPoolSession func(context.Context, bool, func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error) error

type poolLAN struct {
	mu       sync.Mutex
	open     linuxPoolSession
	backend  linuxlan.LinuxBackend
	bound    bool
	host     disklayout.LinuxPoolIdentity
	cacheID  string
	selected string
}

func newPoolLAN(instance string, open linuxPoolSession) *poolLAN {
	adapter := &poolLAN{open: open, selected: instance}
	if instance != "new" {
		adapter.backend.InstanceID = instance
	}
	return adapter
}

func (adapter *poolLAN) session(ctx context.Context, write bool, use func(*linuxlan.LinuxBackend) error) error {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if adapter.selected == "" || adapter.open == nil {
		return errors.New("未选择 Linux 同传目标")
	}
	return adapter.open(ctx, write, func(id disklayout.LinuxPoolIdentity, dir string, available int64, cache *linuxstore.CachePool) error {
		cacheID := ""
		if cache != nil {
			cacheID = cache.PARTUUID
		}
		if adapter.bound && (adapter.host != id || adapter.cacheID != cacheID) {
			return errors.New("同传期间 Linux 存储池已改变，请退出后重新选择")
		}
		adapter.bound, adapter.host, adapter.cacheID = true, id, cacheID
		backend := &adapter.backend
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		if backend.InstanceID != "" {
			row, err := linuxstore.Get(root, backend.InstanceID)
			if err != nil {
				return err
			}
			if row.PoolPARTUUID != id.CloudPARTUUID || row.FSUUID != id.FSUUID || (row.CachePARTUUID != "" && row.CachePARTUUID != cacheID) || (backend.SystemID != "" && backend.SystemID != row.SystemID) {
				return errors.New("Linux 同传实例与登记的存储池或映像不匹配")
			}
			if !imagerelease.ValidSystemID("linux-" + row.SystemID) {
				return errors.New("Linux 系统标识超出同传协议长度")
			}
			backend.SystemID = row.SystemID
			if row.CachePARTUUID == "" {
				cache = nil
			}
		}
		backend.PoolDir, backend.PoolPARTUUID, backend.FSUUID = dir, id.CloudPARTUUID, id.FSUUID
		backend.FreeBytes = uint64(max(available, 0))
		backend.SpaceKnown = true
		backend.CacheDir, backend.CachePARTUUID, backend.CacheFreeBytes, backend.ValidateSlot = "", "", 0, nil
		scratch := root
		if cache != nil {
			backend.CacheDir, backend.CachePARTUUID = cache.Dir, cache.PARTUUID
			backend.CacheFreeBytes = uint64(max(cache.Available, 0))
			if cache.PrepareSlot != nil {
				backend.ValidateSlot = linuximage.ValidateWinCacheSlot
			}
			scratch = cache.Transfer
		}
		defer func() { backend.PoolDir, backend.CacheDir, backend.ScratchDir, backend.ValidateSlot = "", "", "", nil }()
		if write {
			if scratch == nil {
				return errors.New("同传暂存卷不可用")
			}
			name := ".lan-" + adapter.selected
			if err := scratch.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			if stat, err := scratch.Lstat(name); err != nil || !stat.IsDir() {
				return errors.New("同传暂存目录不可信")
			}
			backend.ScratchDir = filepath.Join(scratch.Name(), name)
		}
		return use(backend)
	})
}

func (adapter *poolLAN) Inspect(ctx context.Context) (state factorynative.DistributionState, err error) {
	err = adapter.session(ctx, false, func(backend *linuxlan.LinuxBackend) error {
		if backend.InstanceID == "" {
			state = factorynative.DistributionState{SystemID: lanservice.NewLinuxDestination, Empty: true, FreeBytes: backend.FreeBytes}
			if backend.CachePARTUUID != "" {
				state.FreeBytes = backend.CacheFreeBytes
			}
			return nil
		}
		state, err = backend.Inspect(ctx)
		return err
	})
	return
}

func (adapter *poolLAN) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	return adapter.session(ctx, false, func(backend *linuxlan.LinuxBackend) error { return backend.Export(ctx, use) })
}

func (adapter *poolLAN) Preview(ctx context.Context, image imagebundle.Manifest) (preview factorynative.DistributionPreview, err error) {
	raw, ok := strings.CutPrefix(image.SystemID, "linux-")
	if !ok || !imagerelease.ValidSystemID(raw) || !imagerelease.ValidSystemID(image.SystemID) {
		return preview, errors.New("仅接受 Linux 映像")
	}
	err = adapter.session(ctx, true, func(backend *linuxlan.LinuxBackend) error {
		if backend.InstanceID == "" {
			backend.SystemID = raw
		}
		preview, err = backend.Preview(ctx, image)
		return err
	})
	return
}

func (adapter *poolLAN) Stage(ctx context.Context, image imagebundle.Manifest, token string, use factorynative.DistributionUse) error {
	return adapter.session(ctx, true, func(backend *linuxlan.LinuxBackend) error { return backend.Stage(ctx, image, token, use) })
}

func (adapter *poolLAN) Install(ctx context.Context, image imagebundle.Manifest, token string) (receipt factorynative.DistributionReceipt, err error) {
	err = adapter.session(ctx, true, func(backend *linuxlan.LinuxBackend) error {
		receipt, err = backend.Install(ctx, image, token)
		return err
	})
	return
}

func (adapter *poolLAN) Discard(ctx context.Context, image imagebundle.Manifest, token string) error {
	return adapter.session(ctx, true, func(backend *linuxlan.LinuxBackend) error { return backend.Discard(ctx, image, token) })
}

func (adapter *poolLAN) Register(ctx context.Context, system string, history *imagerelease.History) error {
	return adapter.session(ctx, false, func(backend *linuxlan.LinuxBackend) error { return backend.Register(ctx, system, history) })
}

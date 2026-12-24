package factorynative

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

var p3InstanceID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func WithLinuxLANPool(ctx context.Context, write bool, use func(id disklayout.LinuxPoolIdentity, dir string, available int64, cache *linuxstore.CachePool) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if use == nil {
		return errors.New("缺少 Linux 同传存储池操作")
	}
	return withLinuxLANPool(ctx, write, use)
}

func prepareP3Pool(ctx context.Context, root *os.Root, cache *linuxstore.CachePool, write bool) error {
	if !write || ctx.Err() != nil {
		return ctx.Err()
	}
	stores := []*os.Root{root}
	if cache != nil && cache.Root != nil {
		stores = append(stores, cache.Root)
	}
	for _, store := range stores {
		prefix := "."
		if store != root {
			prefix = ".linux-"
		}
		entries, err := fs.ReadDir(store.FS(), ".")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			id, importing := strings.CutPrefix(entry.Name(), prefix+"import-")
			if !importing {
				var deleting bool
				id, deleting = strings.CutPrefix(entry.Name(), prefix+"deleting-")
				if !deleting {
					continue
				}
			}
			if !entry.IsDir() || !p3InstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
				return errors.New("Linux 恢复目录归属不明，拒绝自动清理")
			}
			for _, live := range stores {
				name := id
				if live != root {
					name = cachelayout.LinuxDir(id)
				} else if store != root && !importing {
					continue
				}
				if _, err := live.Lstat(name); !errors.Is(err, os.ErrNotExist) {
					return errors.New("Linux 恢复目录与现有实例冲突，需人工核对")
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return linuxstore.RecoverWithCache(ctx, root, cache)
}

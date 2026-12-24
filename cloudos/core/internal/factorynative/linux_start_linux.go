package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxboot"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func CheckP3Start(ctx context.Context, id string) error {
	return CheckP3StartSlot(ctx, id, "")
}

func CheckP3StartSlot(ctx context.Context, id, slotOverride string) error {
	return verifyP3Start(ctx, id, slotOverride, "restore", nil, nil)
}

func ArmP3Start(ctx context.Context, id, mode string, available, claim func() error) error {
	return ArmP3StartSlot(ctx, id, "", mode, available, claim)
}

func ArmP3StartSlot(ctx context.Context, id, slotOverride, mode string, available, claim func() error) error {
	if available == nil || claim == nil {
		return errors.New("缺少本次开机的一次性启动守卫")
	}
	err := verifyP3Start(ctx, id, slotOverride, mode, available, claim)
	if !errors.Is(err, linuxstore.ErrPendingTx) {
		return err
	}
	if err := RecoverP3Instance(ctx, id); err != nil {
		return err
	}
	return verifyP3Start(ctx, id, slotOverride, mode, available, claim)
}

func verifyP3Start(ctx context.Context, id, slotOverride, mode string, available, claim func() error) (result error) {
	isDraft := mode == "draft"
	grubMode := mode
	if isDraft {
		grubMode = "persist"
	}
	if !p3InstanceID.MatchString(id) || strings.Trim(id, "0") == "" || (grubMode != "restore" && grubMode != "persist") {
		return errors.New("请选择有效的 Linux 实例和启动模式")
	}
	if slotOverride != "" && slotOverride != "v0" && slotOverride != "v1" {
		return errors.New("启动还原点必须是 v0 或 v1")
	}
	lock, err := acquireLock(ctx)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lock.Close()) }()
	if available != nil {
		if err := available(); err != nil {
			return err
		}
	}
	withPoolAndSelector := func(run func(identity disklayout.LinuxPoolIdentity, root *os.Root, withSelector func(bool, func(*os.File) error) error) error) error {
		if hasFactoryProfile() {
			return WithFactoryLinuxPool(ctx, func(identity disklayout.LinuxPoolIdentity, dir *os.File, _ int64) error {
				return withPinnedP3(dir, func(root *os.Root, _ string) error {
					return run(identity, root, func(writable bool, use func(*os.File) error) error {
						return withFactoryLinuxSelector(ctx, writable, use)
					})
				})
			})
		}
		return disklayout.WithInstalledPool(ctx, func(installed disklayout.InstalledPool) error {
			return installed.WithLinuxPool(ctx, func(identity disklayout.LinuxPoolIdentity, dir *os.File) error {
				return withPinnedP3(dir, func(root *os.Root, _ string) error {
					return run(identity, root, func(writable bool, use func(*os.File) error) error {
						return installed.WithLinuxSelector(ctx, writable, use)
					})
				})
			})
		})
	}
	return withPoolAndSelector(func(identity disklayout.LinuxPoolIdentity, root *os.Root, withSelector func(bool, func(*os.File) error) error) error {
		if err := verifyP3Receipt(root, id); err != nil {
			return err
		}
		entry, err := linuxstore.Get(root, id)
		if err != nil {
			return err
		}
		if _, err := linuxInventoryRow(identity, entry); err != nil {
			return err
		}
		if entry.HasPendingTx {
			return linuxstore.ErrPendingTx
		}
		if mode == "persist" {
			if _, err := root.Lstat(id + "/draft/armed"); !errors.Is(err, os.ErrNotExist) {
				return errors.New("请先处理待启动的更新草稿，再使用不还原模式")
			}
		}
		chosenSlot := entry.DefaultSlot
		if slotOverride != "" {
			chosenSlot = slotOverride
		}
		if isDraft {
			if entry.Draft == nil {
				return errors.New("此 Linux 实例尚未创建更新草稿")
			}
			chosenSlot = entry.Draft.BaseSlot
		}

		verifyAndArm := func(cache *linuxstore.CachePool) error {
			var instance *os.Root
			if entry.CachePARTUUID != "" {
				if cache == nil || cache.Root == nil || cache.PARTUUID != entry.CachePARTUUID {
					return errors.New("未找到匹配的 WINCACHE Linux 大镜像存储池")
				}
				if err := noAlternateType(cache.Dir, cachelayout.LinuxDir(id), true); err != nil {
					return err
				}
				var err error
				instance, err = factoryDir(cache.Root, cachelayout.LinuxDir(id))
				if err != nil {
					return err
				}
				defer instance.Close()
			}
			manifest := linuxboot.Manifest{InstanceID: id, HostPARTUUID: identity.CloudPARTUUID}
			pool := linuxboot.Pool{PartitionTable: "gpt", PARTUUID: identity.CloudPARTUUID, Filesystem: "ext4", FSUUID: identity.FSUUID}
			pinned := map[string]*os.File{}
			defer func() {
				for _, file := range pinned {
					file.Close()
				}
			}()
			receipts := map[string]linuxboot.FileReceipt{}
			for _, asset := range entry.Members {
				slot := strings.ToLower(asset.Slot)
				directory := id + "/" + slot
				onCache := entry.CachePARTUUID != "" && asset.Kind == "root.ext4"
				targetRoot := root
				if onCache {
					targetRoot, directory = instance, slot
					if err := noAlternateType(instance.Name(), slot, true); err != nil {
						return err
					}
					if err := noAlternateType(instance.Name(), slot+"/"+asset.Kind, false); err != nil {
						return err
					}
				}
				info, err := targetRoot.Lstat(directory)
				if err != nil {
					return err
				}
				stat := info.Sys().(*syscall.Stat_t)
				if !onCache {
					if info.Mode() != os.ModeDir|0700 || stat.Uid != 0 || stat.Gid != 0 {
						return errors.New("Linux 发布槽不属于受保护目录")
					}
				} else if !info.IsDir() || stat.Uid != 0 || stat.Gid != 0 {
					return errors.New("WINCACHE Linux 发布槽目录无效")
				}
				relative := directory + "/" + asset.Kind
				file, err := targetRoot.OpenFile(relative, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
				if err != nil {
					return err
				}
				name := "/cloudos-linux/" + id + "/" + slot + "/" + asset.Kind
				pinned[name] = file
				info, err = file.Stat()
				if err != nil {
					return err
				}
				stat = info.Sys().(*syscall.Stat_t)
				if !onCache {
					if info.Mode() != 0600 || stat.Uid != 0 || stat.Gid != 0 || stat.Nlink != 1 {
						return fmt.Errorf("Linux 发布资源不独占：%s", name)
					}
				} else if !info.Mode().IsRegular() || stat.Uid != 0 || stat.Gid != 0 || stat.Nlink != 1 {
					return fmt.Errorf("WINCACHE Linux 大镜像资源不独占：%s", name)
				}
				receipts[name] = linuxboot.FileReceipt{Size: asset.Size, SHA256: asset.SHA256}
				manifest.Files = append(manifest.Files, name)
			}
			menu, err := linuxboot.MenuEntry(manifest, pool, chosenSlot, grubMode)
			if err != nil {
				return err
			}
			if claim == nil {
				if err := linuxboot.PreflightPublishedFiles(ctx, manifest, pool, receipts, pinned); err != nil {
					return err
				}
			} else {
				memo := openLinuxBootMemo(root, identity.CloudPARTUUID+"/"+identity.FSUUID)
				var digestMemo linuxboot.DigestMemo
				if memo != nil {
					digestMemo = memo
				}
				if err := linuxboot.VerifyPublishedFilesMemo(ctx, manifest, pool, receipts, pinned, digestMemo); err != nil {
					return err
				}
				_ = memo.save()
			}
			if claim != nil && entry.CachePARTUUID != "" && grubMode == "persist" {
				if err := linuxstore.EnsureWorkingLayerWithCache(ctx, root, id, chosenSlot, isDraft, cache); err != nil {
					return err
				}
			}
			return withSelector(claim != nil, func(env *os.File) error {
				if claim == nil {
					return nil
				}
				if isDraft {
					if err := linuxstore.ArmDraftBoot(root, id); err != nil {
						return err
					}
				}
				return linuxboot.ArmOneShotWithClaim(env, menu.ID, claim)
			})
		}

		if entry.CachePARTUUID != "" {
			if !hasFactoryProfile() {
				return errors.New("当前环境不支持 WINCACHE Linux 镜像池")
			}
			needCacheWrite := claim != nil && grubMode == "persist"
			return withFactoryLinuxCacheLocked(ctx, needCacheWrite, func(cache *linuxstore.CachePool, _ string) error {
				return verifyAndArm(cache)
			})
		}
		return verifyAndArm(nil)
	})
}

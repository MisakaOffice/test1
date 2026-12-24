package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/shared/vhdhandoff"
)

const standaloneBootNote = "映像将保存到本机系统映像存储。尚未验证原生启动，不会加入启动选单。"

func standaloneInstancePool() bool {
	_, err := os.Lstat(profilePath)
	return errors.Is(err, os.ErrNotExist)
}

func StandaloneInstancePoolAvailable(ctx context.Context) bool {
	return disklayout.WithInstalledPool(ctx, func(disklayout.InstalledPool) error { return nil }) == nil
}

func withStandaloneInstancePool(ctx context.Context, write bool, manifest *imagebundle.Manifest, use func(systemcatalog.Catalog, InstancePreparation, string) error) (result error) {
	return withStandaloneCatalog(ctx, write, manifest, func(catalog systemcatalog.Catalog, pool disklayout.InstalledPool) error {
		if manifest == nil {
			return use(catalog, nil, standaloneBootNote)
		}
		registered, template, err := standalonePreparation(ctx, pool)
		if err != nil {
			return use(catalog, nil, standaloneBootNote+err.Error())
		}
		prepare := func(poolID, instanceID, dir string) ([]systemcatalog.Artifact, error) {
			target := InstanceBCDTarget{registered.disk, registered.esp, registered.cache, poolID, instanceID}
			return writeInstanceAssets(ctx, dir, *manifest, target, template)
		}
		return use(catalog, prepare, "将生成独立工作盘和启动配置。导入后请在编辑菜单部署独立引导。")
	})
}

func withStandaloneCatalog(ctx context.Context, write bool, manifest *imagebundle.Manifest, use func(systemcatalog.Catalog, disklayout.InstalledPool) error) (result error) {
	lock, err := acquireLock(ctx)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lock.Close()) }()
	return disklayout.WithInstalledPool(ctx, func(pool disklayout.InstalledPool) error {
		point := fmt.Sprintf("/proc/self/fd/%d", pool.Cache.Fd())
		if err := noAlternateType(point, ".", true); err != nil {
			return err
		}
		perform := func() error {
			if manifest != nil {
				if err := (versionMount{point: point}).checkSpace(instanceManifestBytes(*manifest)); err != nil {
					return err
				}
			}
			return use(standaloneCatalog(pool), pool)
		}
		if write || manifest != nil {
			return withStandalonePoolGuard(point, perform)
		}
		return perform()
	})
}

func standaloneCatalog(pool disklayout.InstalledPool) systemcatalog.Catalog {
	control := fmt.Sprintf("/proc/self/fd/%d", pool.Control.Fd())
	return systemcatalog.Catalog{
		Dir:           filepath.Join(control, "cloudos-standalone-"+strings.ToLower(pool.Identity.DiskGUID)),
		BackingDir:    fmt.Sprintf("/proc/self/fd/%d", pool.Cache.Fd()),
		BackingHandle: pool.Cache,
		CheckCacheDir: func(_ string, dir *os.Root, _ bool) error {
			return noAlternateType(dir.Name(), ".", true)
		},
	}
}

func withStandalonePoolGuard(point string, use func() error) (result error) {
	if err := checkEFIFS(); err != nil {
		return err
	}
	if err := noAlternateType(point, "CloudOS", true); err != nil {
		return err
	}
	if err := noAlternateType(point+"/CloudOS", "Control", true); err != nil {
		return err
	}
	root, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer root.Close()
	cloud, err := factoryDir(root, "CloudOS")
	if err != nil {
		return err
	}
	defer cloud.Close()
	control, err := cloud.OpenFile("Control", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, control.Close()) }()
	if info, err := control.Stat(); err != nil || !rootOwned(info, true) {
		return errors.Join(errors.New("untrusted WINCACHE handoff control directory"), err)
	}
	if err := syscall.Flock(int(control.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another native startup or storage operation is active: %w", err)
	}
	if _, err := (linuxEFI{}).read("BootNext"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("pending or unreadable UEFI BootNext; Windows image import is blocked")
	}
	if err := clearConsumedRepairIntent(); err != nil {
		return err
	}
	if _, err := cloud.Lstat(filepath.Join("Control", vhdhandoff.PendingName)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("pending or unreadable Windows handoff; image import is blocked")
	}
	return use()
}

package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/guestool/internal/disklayout"
	"clouddesktop/guestool/internal/imagebundle"
	"clouddesktop/guestool/internal/systemcatalog"
	"clouddesktop/guestool/internal/vhdhandoff"
)

const standalonePoolName = "CloudOS-Standalone-Instances"
const standaloneBootNote = "映像将保存到本机系统映像存储。尚未验证原生启动，不会加入启动选单。"

func standaloneInstancePool() bool {
	_, err := os.Lstat(profilePath)
	return errors.Is(err, os.ErrNotExist)
}

func StandaloneInstancePoolAvailable(ctx context.Context) bool {
	return disklayout.WithInstalledPool(ctx, func(disklayout.InstalledPool) error { return nil }) == nil
}

func withStandaloneInstancePool(ctx context.Context, write bool, manifest *imagebundle.Manifest, use func(systemcatalog.Catalog, InstancePreparation, string) error) (result error) {
	lock, err := acquireLock()
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lock.Close()) }()
	return disklayout.WithInstalledPool(ctx, func(pool disklayout.InstalledPool) error {
		point := fmt.Sprintf("/proc/self/fd/%d", pool.Cache.Fd())
		control := fmt.Sprintf("/proc/self/fd/%d", pool.Control.Fd())
		if err := noAlternateType(point, ".", true); err != nil {
			return err
		}
		perform := func() error {
			if manifest != nil {
				if err := (versionMount{point: point}).checkSpace(instanceManifestBytes(*manifest)); err != nil {
					return err
				}
			}
			backing := filepath.Join(point, standalonePoolName)
			if _, err := os.Lstat(backing); err == nil {
				if err := noAlternateType(point, standalonePoolName, true); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			catalog := systemcatalog.Catalog{
				Dir:        filepath.Join(control, "cloudos-standalone-"+strings.ToLower(pool.Identity.DiskGUID)),
				BackingDir: backing,
			}
			return use(catalog, nil, standaloneBootNote)
		}
		if write || manifest != nil {
			return withStandalonePoolGuard(point, perform)
		}
		return perform()
	})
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
	if _, err := cloud.Lstat(filepath.Join("Control", vhdhandoff.PendingName)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("pending or unreadable Windows handoff; image import is blocked")
	}
	return use()
}

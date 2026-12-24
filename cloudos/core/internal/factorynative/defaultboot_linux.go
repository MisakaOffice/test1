//go:build linux

package factorynative

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/defaultboot"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxstore"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

type DefaultBootStatus struct {
	Configured    bool   `json:"configured"`
	Kind          string `json:"kind,omitempty"`
	InstanceID    string `json:"instanceId,omitempty"`
	PoolID        string `json:"poolId,omitempty"`
	Slot          string `json:"slot,omitempty"`
	Mode          string `json:"mode,omitempty"`
	TimeoutMS     uint32 `json:"timeoutMs,omitempty"`
	Label         string `json:"label,omitempty"`
	SelectorReady bool   `json:"selectorReady"`
	Reason        string `json:"reason,omitempty"`
}

func withBootESP(ctx context.Context, writable bool, use func(*os.Root) error) (result error) {
	if hasFactoryProfile() {
		return withFactoryESPRoot(ctx, writable, use)
	}
	return disklayout.WithInstalledPool(ctx, func(pool disklayout.InstalledPool) error {
		return pool.WithWindowsESP(ctx, writable, func(root *os.Root, _ io.ReaderAt, _, _ uint64) error {
			return use(root)
		})
	})
}

// withBootESPWrite serializes writes to the boot selector while tolerating a
// running prewarm. Prewarm holds the selector lock shared for as long as it
// waits for a boot request; a yield makes it unwind so the write can proceed.
func withBootESPWrite(ctx context.Context, use func(*os.Root) error) error {
	return retryBootESPWrite(ctx, func() error {
		return withBootESP(ctx, true, use)
	}, prewarmActive, requestPrewarmYield, nativeLockTimeout, nativePrewarmLockTimeout, nativeLockPoll)
}

func withFactoryESPRoot(ctx context.Context, writable bool, use func(*os.Root) error) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	registered, err := loadProfile()
	if err != nil {
		return err
	}
	host := linuxHost{registered: registered}
	state, err := host.identify(ctx)
	if err != nil {
		return err
	}
	if !state.disk.installed {
		return errors.New("当前未运行在登记的本机安装版 CloudOS P3 根分区上")
	}
	if writable && state.next != nil {
		return errors.New("UEFI BootNext 已有待执行的启动请求，拒绝修改默认启动配置")
	}
	part := state.disk.parts[0]
	if err := probeFS(ctx, part.path, "vfat", ""); err != nil {
		return err
	}
	point, err := os.MkdirTemp("/run", "cloudos-defaultboot-esp-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.Remove(point)) }()
	flags := uintptr(syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME)
	wantOpt := "rw"
	if !writable {
		flags |= syscall.MS_RDONLY
		wantOpt = "ro"
	}
	if err := syscall.Mount(part.path, point, "vfat", flags, ""); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, syscall.Unmount(point, 0)) }()
	mounts, err := readMounts(mountInfoPath)
	if err != nil {
		return err
	}
	verifiedMount := false
	for _, mount := range mounts {
		if mount.target == point && mount.dev == part.dev && mount.source == part.path && mount.kind == "vfat" && mount.root == "/" && mount.hasOptions(wantOpt, "nosuid", "nodev", "noexec") {
			verifiedMount = true
		}
	}
	if !verifiedMount {
		return errors.New("ESP 挂载点校验失败")
	}
	root, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	if err := verifyInstalledDefaultBootGrub(root); err != nil {
		return err
	}
	return withFactoryBootSelector(ctx, root, writable, func() error {
		return use(root)
	})
}

func verifyInstalledDefaultBootGrub(root *os.Root) error {
	name := "EFI/debian/grub.cfg"
	if hasFactoryProfile() {
		name = "EFI/CloudOS/grub.cfg"
	}
	cfg, err := readLimitedFile(root, name, 512<<10)
	if err != nil {
		return fmt.Errorf("无法读取 %s：%w", name, err)
	}
	return verifyDefaultBootGrubConfig(name, cfg)
}

func withFactoryBootSelector(ctx context.Context, root *os.Root, writable bool, use func() error) (result error) {
	mode := os.O_RDONLY
	lock := syscall.LOCK_SH | syscall.LOCK_NB
	if writable {
		mode = os.O_RDWR
		lock = syscall.LOCK_EX | syscall.LOCK_NB
	}
	selector, err := root.OpenFile(factoryLinuxSelectorPath, mode|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("无法打开 EFI/CloudOS/cloudos-linux.env：%w", err)
	}
	defer func() { result = errors.Join(result, selector.Close()) }()
	if err := syscall.Flock(int(selector.Fd()), lock); err != nil {
		return err
	}
	if err := verifyFactoryLinuxSelector(selector); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := use(); err != nil {
		return err
	}
	if writable {
		if err := selector.Sync(); err != nil {
			return err
		}
	}
	return verifyFactoryLinuxSelector(selector)
}

func readLimitedFile(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("文件类型或大小无效")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("文件超过大小限制")
	}
	return data, nil
}

func writeESPFile(root *os.Root, name string, data []byte) error {
	return writeESPFileAtomic(root, name, data)
}

func readDefaultBootConfig(root *os.Root) (defaultboot.Config, bool, error) {
	data, err := readLimitedFile(root, defaultboot.ConfRelativePath, 4096)
	if errors.Is(err, os.ErrNotExist) {
		return defaultboot.Config{}, false, nil
	}
	if err != nil {
		return defaultboot.Config{}, false, err
	}
	cfg, err := defaultboot.Parse(data)
	if err != nil {
		return defaultboot.Config{}, false, err
	}
	return cfg, true, nil
}

func ensureDefaultBootSelector(root *os.Root) error {
	local, err := readLimitedFileRootPath("/usr/local/libexec/cloudos-defaultboot.efi", 8<<20)
	if err != nil {
		return fmt.Errorf("缺少默认启动选择器文件：%w", err)
	}
	if len(local) < 512 {
		return errors.New("默认启动选择器文件过小")
	}
	receipt, err := readLimitedFileRootPath("/usr/local/libexec/cloudos-defaultboot.efi.sha256", 256)
	if err != nil {
		return fmt.Errorf("缺少默认启动选择器校验值：%w", err)
	}
	want := strings.TrimSpace(string(receipt))
	decoded, decodeErr := hex.DecodeString(want)
	got := sha256.Sum256(local)
	if len(want) != 64 || decodeErr != nil || len(decoded) != sha256.Size || !strings.EqualFold(hex.EncodeToString(got[:]), want) {
		return errors.New("默认启动选择器 SHA-256 校验失败")
	}
	current, err := readLimitedFile(root, defaultboot.EFIRelativePath, 8<<20)
	if err == nil && string(current) == string(local) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeESPFile(root, defaultboot.EFIRelativePath, local)
}

func readLimitedFileRootPath(name string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, errors.New("文件类型或大小无效")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("文件超过大小限制")
	}
	return data, nil
}

func writeDefaultBoot(root *os.Root, cfg defaultboot.Config) error {
	if err := verifyInstalledDefaultBootGrub(root); err != nil {
		return err
	}
	if err := ensureDefaultBootSelector(root); err != nil {
		return err
	}
	data, err := defaultboot.Render(cfg)
	if err != nil {
		return err
	}
	return writeDefaultBootFiles(root, cfg, data)
}

func clearDefaultBoot(root *os.Root) error {
	return clearDefaultBootFiles(root)
}

func linuxBootCmdline(hostPARTUUID, instanceID, slot, mode string) string {
	return fmt.Sprintf("boot=cloudos root=cloudos cloudos.host=%s cloudos.instance=%s cloudos.slot=%s cloudos.mode=%s ro",
		strings.ToLower(hostPARTUUID), instanceID, slot, mode)
}

func copyPoolFileToESP(p3Root *os.Root, srcName string, espRoot *os.Root, dstName string) error {
	src, err := p3Root.OpenFile(srcName, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open Linux boot file %s: %w", srcName, err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 512<<20 {
		return fmt.Errorf("invalid Linux boot file %s", srcName)
	}
	tmp, err := temporaryESPName(dstName)
	if err != nil {
		return err
	}
	dst, err := espRoot.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := errors.Join(dst.Sync(), dst.Close())
	if copyErr != nil || closeErr != nil {
		_ = espRoot.Remove(tmp)
		return errors.Join(copyErr, closeErr)
	}
	return espRoot.Rename(tmp, dstName)
}

func stageLinuxEFIBoot(espRoot, p3Root *os.Root, instanceID, slot, mode string) error {
	destDir, err := stagedLinuxBootDirectory(instanceID, slot, mode)
	if err != nil {
		return err
	}
	if err := espRoot.MkdirAll(destDir, 0700); err != nil {
		return err
	}
	for _, pair := range [][2]string{
		{"cloudos-linux/" + instanceID + "/" + slot + "/kernel", destDir + "/kernel"},
		{"cloudos-linux/" + instanceID + "/" + slot + "/initrd", destDir + "/initrd"},
	} {
		if err := copyPoolFileToESP(p3Root, pair[0], espRoot, pair[1]); err != nil {
			return err
		}
	}
	return nil
}

func defaultBootStatusFromESP(root *os.Root) (DefaultBootStatus, error) {
	status := DefaultBootStatus{}
	if info, err := root.Lstat(defaultboot.EFIRelativePath); err == nil && info.Mode().IsRegular() && info.Size() >= 512 {
		status.SelectorReady = true
	}
	if err := verifyInstalledDefaultBootGrub(root); err != nil {
		status.SelectorReady = false
		status.Reason = err.Error()
	}
	cfg, configured, err := readDefaultBootConfig(root)
	if err != nil {
		status.Reason = "默认启动配置无效：" + err.Error()
		return status, nil
	}
	if !configured {
		return status, nil
	}
	status.Configured = true
	status.Kind = string(cfg.Kind)
	status.InstanceID = cfg.InstanceID
	status.PoolID = cfg.PoolID
	status.Slot = cfg.Slot
	status.Mode = string(cfg.Mode)
	status.TimeoutMS = cfg.TimeoutMS
	status.Label = cfg.Label
	return status, nil
}

func DefaultBootStatusRead(ctx context.Context) (DefaultBootStatus, error) {
	var status DefaultBootStatus
	err := withBootESP(ctx, false, func(root *os.Root) error {
		var err error
		status, err = defaultBootStatusFromESP(root)
		return err
	})
	return status, err
}

func SetDefaultBoot(ctx context.Context, instanceID, kind string) (DefaultBootStatus, error) {
	if !p3InstanceID.MatchString(instanceID) || strings.Trim(instanceID, "0") == "" {
		return DefaultBootStatus{}, errors.New("无效的系统实例标识")
	}
	var status DefaultBootStatus
	switch kind {
	case "windows":
		err := withWindowsOperation(ctx, func(catalog systemcatalog.Catalog, _ profile, verify windowsDeploymentCheck) error {
			row, err := catalog.Inspect(instanceID)
			if err != nil {
				return err
			}
			if row.OSType != "windows" {
				return errors.New("所选系统不是 Windows 实例")
			}
			if row.Busy {
				return errors.New("此系统正在执行其他操作，请稍后再设为默认启动")
			}
			if !row.BootDeploymentReserved {
				return errors.New("请先部署 Windows 独立引导，再设为默认启动")
			}
			if row.WindowsMode() != "persist" {
				return errors.New("Windows 默认启动仅支持不还原模式，请先切换为不还原模式")
			}
			slot := strings.ToLower(row.DefaultSlot)
			if slot == "" {
				slot = "v0"
			}
			if slot == "v1" && row.V1Revision == 0 {
				return errors.New("所选还原点尚未发布")
			}
			var poolID string
			if err := catalog.WithBootFiles(instanceID, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
				if _, err := verify(pool, instance, files); err != nil {
					return err
				}
				poolID = pool
				return nil
			}); err != nil {
				return err
			}
			cfg := defaultboot.Config{
				Kind: defaultboot.KindWindows, InstanceID: instanceID, PoolID: poolID, Slot: slot,
				Mode: defaultboot.ModePersist, TimeoutMS: defaultboot.DefaultTimeoutMS, Label: defaultBootLabel(row.Name),
			}
			return withBootESPWrite(ctx, func(espRoot *os.Root) error {
				if err := writeDefaultBoot(espRoot, cfg); err != nil {
					return err
				}
				var err error
				status, err = defaultBootStatusFromESP(espRoot)
				return err
			})
		})
		return status, err
	case "linux":
		err := withLockedP3StoreWithCache(ctx, false, func(identity disklayout.LinuxPoolIdentity, p3Root *os.Root, _ string, _ int64, cache *linuxstore.CachePool, _ string) error {
			if err := verifyP3Receipt(p3Root, instanceID); err != nil {
				return err
			}
			row, err := linuxstore.Get(p3Root, instanceID)
			if err != nil {
				return err
			}
			if row.HasPendingTx || row.Draft != nil {
				return errors.New("Linux 系统有未处理的更新草稿，请先完成或放弃草稿")
			}
			layers, err := linuxstore.InspectLayersWithCache(ctx, p3Root, instanceID, cache)
			if err != nil {
				return err
			}
			if layers.Draft != nil || layers.DraftArmed {
				return errors.New("Linux 系统有待启动的更新草稿，请先处理后再设为默认启动")
			}
			if layers.ConflictWithV1 {
				return errors.New("Linux 系统的工作层与已发布版本冲突，请先处理后再设为默认启动")
			}
			slot := row.DefaultSlot
			if slot != "v0" && slot != "v1" {
				return errors.New("Linux 系统默认还原点无效")
			}
			mode := row.DefaultMode
			if mode != "restore" && mode != "persist" {
				return errors.New("Linux 系统启动模式无效")
			}
			cfg := defaultboot.Config{
				Kind: defaultboot.KindLinux, InstanceID: instanceID, Slot: slot,
				Mode: defaultboot.Mode(mode), TimeoutMS: defaultboot.DefaultTimeoutMS, Label: defaultBootLabel(row.Name),
				Cmdline: linuxBootCmdline(identity.CloudPARTUUID, instanceID, slot, mode),
			}
			return withBootESPWrite(ctx, func(espRoot *os.Root) error {
				if err := stageLinuxEFIBoot(espRoot, p3Root, cfg.InstanceID, cfg.Slot, string(cfg.Mode)); err != nil {
					return err
				}
				if err := writeDefaultBoot(espRoot, cfg); err != nil {
					return err
				}
				var err error
				status, err = defaultBootStatusFromESP(espRoot)
				return err
			})
		})
		return status, err
	default:
		return DefaultBootStatus{}, errors.New("默认启动系统类型无效")
	}
}

func clearDefaultBootLocked(ctx context.Context) (DefaultBootStatus, error) {
	var status DefaultBootStatus
	err := withBootESPWrite(ctx, func(root *os.Root) error {
		if err := clearDefaultBoot(root); err != nil {
			return err
		}
		var err error
		status, err = defaultBootStatusFromESP(root)
		return err
	})
	return status, err
}

func ClearDefaultBoot(ctx context.Context) (DefaultBootStatus, error) {
	lock, err := acquireLock(ctx)
	if err != nil {
		return DefaultBootStatus{}, err
	}
	defer lock.Close()
	return clearDefaultBootLocked(ctx)
}

func clearDefaultBootForInstanceLocked(ctx context.Context, instanceID, kind string) error {
	if kind != string(defaultboot.KindWindows) && kind != string(defaultboot.KindLinux) {
		return errors.New("默认启动系统类型无效")
	}
	status, err := DefaultBootStatusRead(ctx)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !status.Configured || !sameDefaultBootTarget(status.Kind, status.InstanceID, kind, instanceID) {
		return nil
	}
	_, err = clearDefaultBootLocked(ctx)
	return err
}

func ClearDefaultBootForInstance(ctx context.Context, instanceID, kind string) error {
	lock, err := acquireLock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	return clearDefaultBootForInstanceLocked(ctx, instanceID, kind)
}

func ClearDefaultBootForInstanceLocked(ctx context.Context, instanceID, kind string) error {
	return clearDefaultBootForInstanceLocked(ctx, instanceID, kind)
}

func RefreshDefaultBootForLinux(ctx context.Context, instanceID string) error {
	status, err := DefaultBootStatusRead(ctx)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !status.Configured || status.Kind != string(defaultboot.KindLinux) || !strings.EqualFold(status.InstanceID, instanceID) {
		return nil
	}
	return withLockedP3StoreWithCache(ctx, false, func(identity disklayout.LinuxPoolIdentity, p3Root *os.Root, _ string, _ int64, cache *linuxstore.CachePool, _ string) error {
		if err := verifyP3Receipt(p3Root, instanceID); err != nil {
			return err
		}
		row, err := linuxstore.Get(p3Root, instanceID)
		if err != nil {
			return err
		}
		layers, err := linuxstore.InspectLayersWithCache(ctx, p3Root, instanceID, cache)
		if err != nil {
			return err
		}
		slot := row.DefaultSlot
		mode := row.DefaultMode
		safe := !row.HasPendingTx && row.Draft == nil && layers.Draft == nil && !layers.DraftArmed && !layers.ConflictWithV1 &&
			(slot == "v0" || slot == "v1") && (mode == "restore" || mode == "persist")
		return withBootESPWrite(ctx, func(espRoot *os.Root) error {
			current, configured, readErr := readDefaultBootConfig(espRoot)
			if readErr != nil {
				return nil
			}
			if !configured || current.Kind != defaultboot.KindLinux || !strings.EqualFold(current.InstanceID, instanceID) {
				return nil
			}
			if !safe {
				return clearDefaultBoot(espRoot)
			}
			cfg := defaultboot.Config{
				Kind: defaultboot.KindLinux, InstanceID: instanceID, Slot: slot,
				Mode: defaultboot.Mode(mode), TimeoutMS: defaultboot.DefaultTimeoutMS, Label: defaultBootLabel(row.Name),
				Cmdline: linuxBootCmdline(identity.CloudPARTUUID, instanceID, slot, mode),
			}
			if err := stageLinuxEFIBoot(espRoot, p3Root, cfg.InstanceID, cfg.Slot, string(cfg.Mode)); err != nil {
				return err
			}
			return writeDefaultBoot(espRoot, cfg)
		})
	})
}

func RefreshDefaultBootLabel(ctx context.Context, instanceID, name string) error {
	status, err := DefaultBootStatusRead(ctx)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !status.Configured || status.Kind != string(defaultboot.KindWindows) ||
		!strings.EqualFold(status.InstanceID, instanceID) || status.Label == defaultBootLabel(name) {
		return nil
	}
	return withBootESPWrite(ctx, func(espRoot *os.Root) error {
		current, configured, readErr := readDefaultBootConfig(espRoot)
		if readErr != nil || !configured {
			return nil
		}
		next, changed := updateDefaultBootLabel(current, instanceID, name)
		if !changed {
			return nil
		}
		return writeDefaultBoot(espRoot, next)
	})
}

func reconcileDefaultWindowsReturn(ctx context.Context, catalog systemcatalog.Catalog, filter string) (bool, error) {
	var cfg defaultboot.Config
	configured := false
	err := withBootESP(ctx, false, func(root *os.Root) error {
		var readErr error
		cfg, configured, readErr = readDefaultBootConfig(root)
		if readErr != nil {
			return nil
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if !configured || cfg.Kind != defaultboot.KindWindows || cfg.Mode != defaultboot.ModePersist {
		return false, nil
	}
	if filter != "" && !strings.EqualFold(cfg.InstanceID, filter) {
		return false, nil
	}
	row, err := catalog.Inspect(cfg.InstanceID)
	if err != nil {
		if errors.Is(err, systemcatalog.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if row.OSType != "windows" || row.WindowsMode() != "persist" || row.Busy || !row.BootDeploymentReserved {
		return false, nil
	}
	slot := strings.ToUpper(cfg.Slot)
	verify := func(reader io.ReaderAt) error {
		_, err := verifyWindowsReturnChain(reader, cfg.InstanceID, slot, true)
		return err
	}
	if err := catalog.ReconcileExternalWindowsReturn(cfg.InstanceID, "persist", verify, nil); err != nil {
		if errors.Is(err, systemcatalog.ErrBusy) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

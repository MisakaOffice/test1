package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/desktop"
	"clouddesktop/cloudos/core/internal/desktopvolume"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/nativegate"
	"clouddesktop/cloudos/core/internal/nativevhd"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
	"clouddesktop/cloudos/core/internal/userdisk"
)

type nativeDesktop struct {
	config    nativeConfig
	binding   *desktopBinding
	selection nativevhd.Selection
	manager   nativevhd.Manager
}

func (device nativeDesktop) request() nativeRequest {
	return nativeRequest{SystemID: device.selection.SystemID, Version: device.selection.Version, Role: device.selection.Role}
}

func (device nativeDesktop) Check(ctx context.Context) error {
	if err := disklayout.ValidateInstalled(ctx, nativeMounts, device.config.Identity); err != nil {
		return err
	}
	result, err := nativeUnderLock(ctx, "native-status", device.request(), device.config, device.binding)
	if err != nil {
		return err
	}
	reply, ok := result.(nativeReply)
	if !ok || !reply.Ready {
		if reply.Reason != "" {
			return errors.New(reply.Reason)
		}
		return errors.New("Windows 尚未完成启动准备")
	}
	return nil
}

func (device nativeDesktop) CheckOffline(ctx context.Context) error {
	return checkOffline(ctx, device.config.Identity.CachePARTUUID)
}

func (device nativeDesktop) Capture(ctx context.Context, file *os.File, report func(done, total int64)) error {
	if err := device.CheckOffline(ctx); err != nil {
		return err
	}
	reserve := uint64(1 << 30)
	var root, repo syscall.Stat_t
	if err := syscall.Stat("/", &root); err != nil {
		return err
	}
	if err := syscall.Fstat(int(file.Fd()), &repo); err != nil {
		return err
	}
	if root.Dev == repo.Dev {
		reserve = 12 << 30
	}
	return device.manager.CaptureDesktopWithOptions(ctx, device.selection, file, nativevhd.DesktopCaptureOptions{
		Progress: report,
		CheckSpace: func(size int64) error {
			var space syscall.Statfs_t
			if err := syscall.Fstatfs(int(file.Fd()), &space); err != nil {
				return fmt.Errorf("检查快照仓库可用空间: %w", err)
			}
			blockSize := space.Frsize
			if blockSize == 0 {
				blockSize = space.Bsize
			}
			if blockSize <= 0 || space.Bavail > math.MaxUint64/uint64(blockSize) {
				return errors.New("快照仓库可用空间无效")
			}
			free := space.Bavail * uint64(blockSize)
			if uint64(size)+reserve > free {
				return fmt.Errorf("快照仓库空间不足（需保留 %d GiB）: %w", reserve>>30,
					&nativevhd.CapacityError{RequiredBytes: uint64(size) + reserve, AvailableBytes: free})
			}
			return nil
		},
	})
}

func (device nativeDesktop) Restore(ctx context.Context, file *os.File, digest string) error {
	if err := device.CheckOffline(ctx); err != nil {
		return err
	}
	if err := device.manager.RestoreDesktop(ctx, device.selection, file, digest); err != nil {
		return err
	}
	return clearLease()
}

func (device nativeDesktop) Schedule(ctx context.Context) error {
	conf := device.config
	conf.RestoreGuest = false
	result, err := nativeUnderLock(ctx, "native-start", device.request(), conf, device.binding)
	if err != nil {
		return err
	}
	reply, ok := result.(nativeReply)
	if !ok || !reply.Ready || !reply.BootNext {
		return errors.New("Windows 启动项未确认；不会重启")
	}
	return nil
}

func rebootDesktop(ctx context.Context) error {
	_, err := cloudosruntime.Power(ctx, "reboot")
	return err
}

func desktopInstalled(ctx context.Context, system string, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
	if !validNativeID(system) || !req.Valid() {
		return desktop.Reply{}, errNativeArguments
	}
	if os.Geteuid() != 0 {
		return desktop.Reply{}, errors.New("CloudOS 运行时没有本机维护权限")
	}
	registration, err := selectDesktopRegistration(os.Lstat)
	if err != nil {
		return desktop.Reply{}, err
	}
	if req.Action == "desktop-image" && registration != factoryNativeConfigPath {
		return desktop.Reply{}, errors.New("仅已完成还原点迁移的出厂桌面支持映像维护")
	}
	switch registration {
	case factoryNativeConfigPath:
		return factoryNativeDesktopInstalled(ctx, system, req)
	case nativeConfigPath:
		return managedNativeDesktop(ctx, system, req, progress)
	case volumeConfigPath:
		return registeredVolumeDesktop(ctx, system, req, progress)
	default:
		return desktop.Reply{}, errors.New("这个系统还没有登记为本机可启动的 Windows；不会覆盖磁盘。")
	}
}

func managedNativeDesktop(ctx context.Context, system string, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
	conf, err := readNativeConfig()
	if err != nil {
		return desktop.Reply{}, err
	}
	if err = disklayout.ValidateInstalled(ctx, nativeMounts, conf.Identity); err != nil {
		return desktop.Reply{}, err
	}
	outside, err := nativeOuterLock()
	if err != nil {
		return desktop.Reply{}, err
	}
	defer outside.Close()
	manager := nativevhd.Manager{Root: nativeRoot}
	current, err := manager.CurrentSelection(ctx)
	if err != nil {
		return desktop.Reply{}, err
	}
	if current == nil || current.SystemID != system {
		return desktop.Reply{}, errors.New("这个 Windows 系统尚未设置为本机启动桌面；请先由管理员完成部署")
	}
	binding := callerBinding(conf)
	bound := binding != nil && slices.Contains(binding.Systems, system)
	if current.Role != "guest" && !(current.Role == "user" && bound) {
		return desktop.Reply{}, errors.New("当前系统工作盘不属于此登录身份，请联系管理员")
	}
	commitments, err := (userdisk.Manager{Root: nativeRoot, RegistryRoot: nativeRegistry}).Commitments(ctx)
	if err != nil {
		return desktop.Reply{}, err
	}
	manager.OtherReservedBytes = uint64(commitments)
	owner := "guest"
	if current.Role == "user" {
		owner = binding.Owner
	}
	device := nativeDesktop{config: conf, binding: binding, selection: *current, manager: manager}
	scope := strings.Join([]string{system, current.Role, owner}, "\x00")
	identity := strings.Join([]string{"vhdx", conf.Identity.DiskGUID, conf.Identity.CachePARTUUID, current.Role, owner}, "/")
	return runDesktop(ctx, conf.SystemsDir, system, scope, identity, current.BaseKey(), &device, req, progress)
}

func registeredVolumeDesktop(ctx context.Context, system string, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
	var profile desktopvolume.Profile
	if err := readRegisteredConfig(volumeConfigPath, &profile); err != nil {
		return desktop.Reply{}, err
	}
	if profile.SystemID != system {
		return desktop.Reply{}, errors.New("所选系统与本机登记的 Windows 不符")
	}
	device := desktopvolume.Volume{Profile: profile}
	if err := device.Check(ctx); err != nil {
		return desktop.Reply{}, err
	}
	identity := strings.Join([]string{"ntfs", profile.MachineUUID, profile.DiskGUID, profile.OSPartUUID, profile.RepositoryUUID}, "/")
	return runDesktop(ctx, "/tci/systems", system, system, identity, "", &device, req, progress)
}

func trustDesktopDir(path string) error {
	for part := path; ; part = filepath.Dir(part) {
		st, err := os.Lstat(part)
		if err != nil {
			return err
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !ok || !st.IsDir() || stat.Uid != 0 || st.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("快照存储目录不受保护：%s", part)
		}
		if part == "/" {
			return nil
		}
	}
}

func desktopStateDir(repository, scope string, create bool) (string, error) {
	return protectedDesktopStateDir(repository, create, ".cloudos-desktop", fmt.Sprintf("%x", sha256.Sum256([]byte(scope))))
}

func protectedDesktopStateDir(repository string, create bool, components ...string) (string, error) {
	if !filepath.IsAbs(repository) || filepath.Clean(repository) != repository {
		return "", errors.New("本机快照仓库路径无效")
	}
	if err := trustDesktopDir(repository); err != nil {
		return "", err
	}
	for _, component := range components {
		parent := repository
		repository = filepath.Join(repository, component)
		if create {
			if err := os.Mkdir(repository, 0700); err == nil {
				if err = nativegate.SyncDir(parent); err != nil {
					return "", err
				}
			} else if !os.IsExist(err) {
				return "", err
			}
		}
		st, err := os.Lstat(repository)
		if !create && os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		var up syscall.Stat_t
		if err = syscall.Stat(parent, &up); err != nil {
			return "", err
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !st.IsDir() || !ok || stat.Uid != 0 || st.Mode().Perm() != 0700 || up.Dev != stat.Dev {
			return "", errors.New("快照目录的身份、权限或挂载点不符")
		}
	}
	return repository, nil
}

func runDesktop(ctx context.Context, repository, system, scope, identity, generation string, device desktop.Device, req desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
	if repository != layerSystemsDir {
		var rootStat, repoStat syscall.Stat_t
		if err := syscall.Stat("/", &rootStat); err != nil {
			return desktop.Reply{}, err
		}
		if err := syscall.Stat(repository, &repoStat); err != nil || rootStat.Dev == repoStat.Dev {
			return desktop.Reply{}, errors.New("已登记的外部快照仓库未挂载，不会写入系统盘")
		}
	}
	dir, err := desktopStateDir(repository, scope, req.Action != "desktop-status")
	if err != nil {
		return desktop.Reply{}, err
	}
	controller := desktop.Controller{Directory: dir, SystemID: system, Binding: identity, Generation: generation, Device: device, Reboot: rebootDesktop, Progress: progress}
	if dir == "" {
		return controller.InitialStatus(ctx), nil
	}
	lock, err := lockDesktopDir(dir)
	if err != nil {
		return desktop.Reply{}, err
	}
	defer lock.Close()
	return controller.Do(ctx, req)
}

func lockDesktopDir(dir string) (*os.File, error) {
	lock, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("有另一项启动或快照操作正在执行")
	}
	return lock, nil
}

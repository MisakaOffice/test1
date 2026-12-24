//go:build linux

package factorynative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuximage"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

const (
	factoryP3ReserveBytes       int64 = 3 << 30
	factoryWinCacheReserveBytes int64 = 4 << 30
	linuxCachePoolName                = cachelayout.Systems
	userDataCacheName                 = cachelayout.UserData
)

func hasFactoryProfile() bool {
	info, err := os.Lstat(profilePath)
	return err == nil && info.Mode().IsRegular()
}

func FactoryLinuxPoolAvailable(ctx context.Context) bool {
	if !hasFactoryProfile() {
		return false
	}
	if info, err := os.Lstat("/cloudos-linux/.pool.json"); err != nil || !info.Mode().IsRegular() {
		return false
	}
	return WithFactoryLinuxPool(ctx, func(_ disklayout.LinuxPoolIdentity, _ *os.File, _ int64) error {
		return nil
	}) == nil
}

func readExt4SuperUUID(blockPath string) (string, error) {
	f, err := os.OpenFile(blockPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var super [120]byte
	if _, err := f.ReadAt(super[:], 1024); err != nil {
		return "", err
	}
	if super[56] != 0x53 || super[57] != 0xef {
		return "", errors.New("P3 分区不是有效的 ext4 文件系统")
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", super[104:108], super[108:110], super[110:112], super[112:114], super[114:120]), nil
}

func expectedFactoryPoolSidecar(id disklayout.LinuxPoolIdentity) []byte {
	data, _ := json.Marshal(struct {
		Protocol int `json:"protocol"`
		disklayout.LinuxPoolIdentity
	}{1, id})
	return append(data, '\n')
}

func WithFactoryLinuxPool(ctx context.Context, use func(id disklayout.LinuxPoolIdentity, dir *os.File, reserveBytes int64) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	registered, err := loadProfile()
	if err != nil {
		return err
	}
	if err := checkMachine(registered); err != nil {
		return err
	}
	disk, err := findDisk(ctx, registered)
	if err != nil {
		return err
	}
	if !disk.installed {
		return errors.New("当前未运行在登记的本机安装版 CloudOS P3 根分区上")
	}
	mounts, err := readMounts(mountInfoPath)
	if err != nil {
		return err
	}
	for _, mount := range mounts {
		if mount.target == "/cloudos-linux" || strings.HasPrefix(mount.target, "/cloudos-linux/") {
			return errors.New("P3 Linux 存储池存在额外挂载")
		}
	}
	fsUUID, err := readExt4SuperUUID(disk.parts[2].path)
	if err != nil {
		return err
	}
	p3PartUUID := strings.ToLower(disk.table.parts[2].id.String())
	if strings.EqualFold(fsUUID, p3PartUUID) {
		return errors.New("P3 PARTUUID 与 ext4 UUID 不能相同")
	}
	id := disklayout.LinuxPoolIdentity{
		DiskGUID:      strings.ToLower(registered.disk.String()),
		CloudPARTUUID: p3PartUUID,
		FSUUID:        fsUUID,
	}

	rootStat, err := os.Stat("/")
	if err != nil {
		return err
	}
	rootDev := rootStat.Sys().(*syscall.Stat_t).Dev

	fd, err := syscall.Open("/cloudos-linux", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), "/cloudos-linux")
	defer dir.Close()
	dirInfo, err := dir.Stat()
	if err != nil {
		return err
	}
	dirStat := dirInfo.Sys().(*syscall.Stat_t)
	if dirInfo.Mode() != os.ModeDir|0700 || dirStat.Uid != 0 || dirStat.Gid != 0 || dirStat.Dev != rootDev {
		return errors.New("P3 /cloudos-linux 必须是本机根分区上的 root 0700 私有目录")
	}

	sfd, err := syscall.Openat(int(dir.Fd()), ".pool.json", syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	sidecarFile := os.NewFile(uintptr(sfd), ".pool.json")
	sInfo, sErr := sidecarFile.Stat()
	if sErr != nil {
		sidecarFile.Close()
		return sErr
	}
	sStat := sInfo.Sys().(*syscall.Stat_t)
	if sInfo.Mode() != 0600 || sStat.Uid != 0 || sStat.Gid != 0 || sStat.Nlink != 1 || sStat.Dev != rootDev {
		sidecarFile.Close()
		return errors.New("P3 /cloudos-linux/.pool.json 权限或挂载归属无效")
	}
	wantSidecar := expectedFactoryPoolSidecar(id)
	gotSidecar, rErr := io.ReadAll(io.LimitReader(sidecarFile, int64(len(wantSidecar)+1)))
	sidecarFile.Close()
	if rErr != nil || !bytes.Equal(gotSidecar, wantSidecar) {
		return errors.New("P3 /cloudos-linux/.pool.json 登记身份与本机磁盘及文件系统不匹配")
	}
	return use(id, dir, factoryP3ReserveBytes)
}

func withAnyP3Inventory(ctx context.Context, use func(disklayout.LinuxPoolIdentity, *os.Root) error) error {
	if hasFactoryProfile() {
		return WithFactoryLinuxPool(ctx, func(id disklayout.LinuxPoolIdentity, dir *os.File, _ int64) error {
			root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
			if err != nil {
				return err
			}
			defer root.Close()
			return use(id, root)
		})
	}
	return disklayout.WithInstalledPool(ctx, func(pool disklayout.InstalledPool) error {
		return withP3Inventory(ctx, pool, use)
	})
}

func verifyEmptyGrubSelectorBlock(data []byte) error {
	if len(data) != 1024 {
		return errors.New("Linux 一次性引导选择器文件长度必须为 1024 字节")
	}
	body, ok := strings.CutPrefix(string(data), "# GRUB Environment Block\n")
	if !ok {
		return errors.New("Linux 一次性引导选择器缺少 GRUB 环境头")
	}
	for _, warning := range []string{
		"# WARNING: Do not edit this file by tools other than grub-editenv!!!\n",
		"# WARNING: Do not edit this file by tools other than grub2-editenv!!!\n",
	} {
		if rem, present := strings.CutPrefix(body, warning); present {
			body = rem
			break
		}
	}
	if strings.TrimRight(body, "#") != "next_entry=\n" {
		return errors.New("Linux 一次性引导选择器已被占用或内容异常")
	}
	return nil
}

func withFactoryLinuxSelector(ctx context.Context, writable bool, use func(*os.File) error) (result error) {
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
	if state.next != nil {
		return errors.New("UEFI BootNext 已有待执行的启动请求，拒绝同时设置 Linux 一次性启动")
	}
	part := state.disk.parts[0]
	if err := probeFS(ctx, part.path, "vfat", ""); err != nil {
		return err
	}
	point, err := os.MkdirTemp("/run", "cloudos-factory-linux-esp-")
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
	var verifiedMount bool
	for _, m := range mounts {
		if m.target == point && m.dev == part.dev && m.source == part.path && m.kind == "vfat" && m.root == "/" && m.hasOptions(wantOpt, "nosuid", "nodev", "noexec") {
			verifiedMount = true
		}
	}
	if !verifiedMount {
		return errors.New("ESP 挂载点校验失败")
	}

	espRoot, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, espRoot.Close()) }()

	espUUID := strings.ToLower(registered.esp.String())
	p3UUID := strings.ToLower(state.disk.table.parts[2].id.String())
	requiredTokens := []string{"/EFI/CloudOS/cloudos-linux.env", espUUID, p3UUID, "cloudos-linux-([0-9a-f]{32})-(v0|v1)-(restore|persist)"}
	checkCfg := func(rel string, required bool) error {
		cfgBytes, err := espRoot.ReadFile(rel)
		if err != nil {
			if !required && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("无法读取 %s：%w", rel, err)
		}
		cfg := string(cfgBytes)
		for _, token := range requiredTokens {
			if !strings.Contains(cfg, token) {
				return fmt.Errorf("%s 尚未启用受控 Linux 一次性引导选择器（缺少 %s）", rel, token)
			}
		}
		return nil
	}
	if err := checkCfg("EFI/CloudOS/grub.cfg", true); err != nil {
		return err
	}
	if err := checkCfg("boot/grub/grub.cfg", false); err != nil {
		return err
	}

	openMode := os.O_RDONLY
	lockFlag := syscall.LOCK_SH | syscall.LOCK_NB
	if writable {
		openMode = os.O_RDWR
		lockFlag = syscall.LOCK_EX | syscall.LOCK_NB
	}
	envFile, err := espRoot.OpenFile("EFI/CloudOS/cloudos-linux.env", openMode|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("无法打开 EFI/CloudOS/cloudos-linux.env：%w", err)
	}
	defer func() { result = errors.Join(result, envFile.Close()) }()
	if err := syscall.Flock(int(envFile.Fd()), lockFlag); err != nil {
		return err
	}
	buf := make([]byte, 1025)
	n, readErr := envFile.ReadAt(buf, 0)
	if !errors.Is(readErr, io.EOF) {
		return fmt.Errorf("读取选择器失败：%w", readErr)
	}
	if err := verifyEmptyGrubSelectorBlock(buf[:n]); err != nil {
		return err
	}
	if err := use(envFile); err != nil {
		return err
	}
	if writable {
		return envFile.Sync()
	}
	return nil
}

func EnsureLinuxCacheDirectory(winCachePoint string) error {
	_, err := checkManagedCacheDirectory(winCachePoint, linuxCachePoolName, true)
	return err
}

func checkManagedCacheDirectory(point, dirName string, create bool) (bool, error) {
	dir, err := openManagedCacheDirectory(point, dirName, create)
	if err != nil || dir == nil {
		return false, err
	}
	return true, dir.Close()
}

func openManagedCacheDirectory(point, dirName string, create bool) (*os.Root, error) {
	if dirName != linuxCachePoolName && dirName != userDataCacheName {
		return nil, errors.New("未知的 WINCACHE 目录")
	}
	root, err := os.OpenRoot(point)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	cloud, err := distributionChild(root, filepath.Dir(dirName), create, func(dir *os.Root, fresh bool) error {
		return checkLinuxCacheACL(dir, fresh, false)
	})
	if errors.Is(err, errNoDistributionScratch) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer cloud.Close()
	target, err := distributionChild(cloud, filepath.Base(dirName), create, func(dir *os.Root, fresh bool) error {
		return checkLinuxCacheACL(dir, fresh, true)
	})
	if errors.Is(err, errNoDistributionScratch) {
		return nil, nil
	}
	return target, err
}

func checkLinuxCacheACL(dir *os.Root, fresh, private bool) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	target := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	if err := noAlternateType(target, ".", true); err != nil {
		return err
	}
	if fresh {
		if !private {
			return protectFirstInstall(target)
		}
		if err := syscall.Setxattr(target, "system.ntfs_acl", instanceDirectoryDescriptor(), 0); err != nil {
			return err
		}
		if err := file.Sync(); err != nil {
			return err
		}
	}
	acl, err := versionDescriptor(target)
	if err != nil || private && !bytes.Equal(acl, instanceDirectoryDescriptor()) {
		return errors.Join(fmt.Errorf("WINCACHE %s 目录保护权限不符", dir.Name()), err)
	}
	return nil
}

func buildFactoryLinuxCachePool(registered profile, winCachePoint string, write bool) (*linuxstore.CachePool, func() error, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(winCachePoint, &st); err != nil {
		return nil, nil, err
	}
	unit := uint64(st.Frsize)
	if unit == 0 {
		unit = uint64(st.Bsize)
	}
	if unit == 0 || st.Blocks == 0 || st.Bavail > st.Blocks || st.Blocks > math.MaxInt64/unit {
		return nil, nil, errors.New("WINCACHE NTFS 容量数据无效")
	}
	free := int64(st.Bavail * unit)
	avail := int64(0)
	if free > factoryWinCacheReserveBytes {
		avail = free - factoryWinCacheReserveBytes
	}
	cacheDir := filepath.Join(winCachePoint, linuxCachePoolName)
	cacheRoot, err := openManagedCacheDirectory(winCachePoint, linuxCachePoolName, write)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() error { return nil }
	if cacheRoot != nil {
		cleanup = cacheRoot.Close
	}
	return &linuxstore.CachePool{
		Root:      cacheRoot,
		Dir:       cacheDir,
		PARTUUID:  strings.ToLower(registered.cache.String()),
		Available: avail,
		PrepareSlot: func(ctx context.Context, _, initrdPath, rootExt4Path string) error {
			return linuximage.UpgradeSlotInitrdForWinCache(ctx, initrdPath, rootExt4Path, "", "")
		},
	}, cleanup, nil
}

func mountFactoryLinuxWinCache(ctx context.Context, session portableSession, write bool, use func(point string) error) error {
	called := false
	err := session.store.mount(ctx, write, true, func(mount versionMount) error {
		called = true
		return use(mount.point)
	})
	if called || err == nil || write || !errors.Is(err, ErrCacheRecoverable) {
		return err
	}
	if err := session.store.host.recheck(ctx, session.store.state); err != nil {
		return err
	}
	cache := session.store.state.disk.parts[3]
	serial, _, sErr := readCacheIdentity(ctx, cache)
	if sErr != nil || serial != session.store.seal.CacheSerial {
		return fmt.Errorf("WINCACHE volume serial does not match the factory seal: %v", sErr)
	}
	return withCacheMount(ctx, cache, false, use)
}

// withFactoryLinuxCacheLocked mounts WINCACHE when the caller ALREADY holds acquireLock().
func withFactoryLinuxCacheLocked(ctx context.Context, write bool, use func(cache *linuxstore.CachePool, winCachePoint string) error) error {
	registered, err := loadProfile()
	if err != nil {
		return err
	}
	_, err = openPortableSession(ctx, linuxHost{registered: registered}, false, func(session portableSession) (bool, error) {
		return true, mountFactoryLinuxWinCache(ctx, session, write, func(point string) (result error) {
			cache, cleanup, cErr := buildFactoryLinuxCachePool(registered, point, write)
			if cErr != nil {
				return cErr
			}
			defer func() { result = errors.Join(result, cleanup()) }()
			return use(cache, point)
		})
	})
	return err
}

// WithFactoryLinuxCacheSession acquires the native lock in a private mount namespace, mounts
// WINCACHE, opens the registered P3 Linux metadata pool, and exposes both to use.
func WithFactoryLinuxCacheSession(ctx context.Context, write bool, use func(id disklayout.LinuxPoolIdentity, p3Dir *os.File, p3Reserve int64, cache *linuxstore.CachePool, winCachePoint string) error) error {
	registered, err := loadProfile()
	if err != nil {
		return err
	}
	_, err = withPortableCatalog(ctx, registered.systemID, func(session portableSession) (bool, error) {
		if session.store.host.registered != registered || !session.store.state.disk.installed || write && session.store.state.next != nil {
			return false, errors.New("本机登记已改变、未安装或已有待启动操作")
		}
		return true, mountFactoryLinuxWinCache(ctx, session, write, func(point string) (result error) {
			cache, cleanup, cErr := buildFactoryLinuxCachePool(registered, point, write)
			if cErr != nil {
				return cErr
			}
			defer func() { result = errors.Join(result, cleanup()) }()
			return WithFactoryLinuxPool(ctx, func(id disklayout.LinuxPoolIdentity, dir *os.File, reserve int64) error {
				return use(id, dir, reserve, cache, point)
			})
		})
	})
	return err
}

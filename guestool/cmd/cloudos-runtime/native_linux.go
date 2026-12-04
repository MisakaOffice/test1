package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"clouddesktop/guestool/internal/disklayout"
	"clouddesktop/guestool/internal/layerstore"
	"clouddesktop/guestool/internal/nativegate"
	"clouddesktop/guestool/internal/nativevhd"
	cloudosruntime "clouddesktop/guestool/internal/runtime"
	"clouddesktop/guestool/internal/userdisk"
	"clouddesktop/guestool/internal/vhdhandoff"
	"clouddesktop/guestool/internal/vhdxprep"
)

const nativeRoot = "/mnt/cloudos-wincache/CloudOS"
const nativeRegistry = "/var/lib/cloudos/userdisk"

var nativeMounts = disklayout.Mounts{ESP: "/boot/efi", Cloud: "/", Cache: "/mnt/cloudos-wincache"}

type desktopBinding struct {
	UID     uint32   `json:"uid"`
	Owner   string   `json:"owner_id"`
	SID     string   `json:"windows_sid"`
	Admin   bool     `json:"admin"`
	Systems []string `json:"systems"`
}
type nativeConfig struct {
	Protocol     int                 `json:"protocol"`
	Identity     disklayout.Identity `json:"identity"`
	CloudBoot    string              `json:"cloud_boot"`
	WindowsBoot  string              `json:"windows_boot"`
	SystemsDir   string              `json:"systems_dir,omitempty"`
	Bindings     []desktopBinding    `json:"bindings,omitempty"`
	HandoffKey   string              `json:"handoff_key_hex,omitempty"`
	RestoreGuest bool                `json:"restore_guest_on_start,omitempty"`
}

func readNativeConfig() (nativeConfig, error) {
	var conf nativeConfig
	if err := rejectFactoryCompatibility(); err != nil {
		return conf, err
	}
	err := readRegisteredConfig(nativeConfigPath, &conf)
	if err != nil {
		return conf, err
	}
	if conf.Protocol != 1 {
		return conf, errors.New("unsupported native configuration protocol")
	}
	if conf.SystemsDir == "" {
		conf.SystemsDir = layerSystemsDir
	}
	if !filepath.IsAbs(conf.SystemsDir) || filepath.Clean(conf.SystemsDir) != conf.SystemsDir {
		return conf, errors.New("invalid managed repository path")
	}
	seenUID := map[uint32]bool{}
	seenOwners := map[string]bool{}
	seenSID := map[string]bool{}
	for _, b := range conf.Bindings {
		if b.UID < 1000 || !vhdhandoff.ValidOwner(b.Owner) || !vhdhandoff.ValidSID(b.SID) || seenUID[b.UID] || seenOwners[b.Owner] || seenSID[b.SID] || len(b.Systems) == 0 {
			return conf, errors.New("invalid or ambiguous personal desktop binding")
		}
		seenUID[b.UID], seenOwners[b.Owner], seenSID[b.SID] = true, true, true
		for _, id := range b.Systems {
			if !validNativeID(id) {
				return conf, errors.New("invalid system in personal binding")
			}
		}
	}
	return conf, nil
}

func readRegisteredConfig(name string, output any) error {
	data, err := readRegisteredConfigData(name)
	if err != nil {
		return err
	}
	return nativegate.StrictJSON(data, output)
}

func readRegisteredConfigData(name string) ([]byte, error) {
	for path := name; ; path = filepath.Dir(path) {
		st, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || st.Mode().Perm()&0022 != 0 || st.Mode()&os.ModeSymlink != 0 || path == name && (!st.Mode().IsRegular() || st.Mode().Perm() != 0600 || stat.Nlink != 1) || path != name && !st.IsDir() {
			return nil, errors.New("native configuration must be root-owned with mode 0600 and protected directories")
		}
		if path == "/" {
			break
		}
	}
	return nativegate.ReadFile(name, 32<<10)
}
func callerBinding(conf nativeConfig) *desktopBinding {
	if os.Geteuid() != 0 {
		return nil
	}
	uid, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	name := os.Getenv("SUDO_USER")
	if err != nil || uid < 1000 || name == "" || name == "tci" || name == "nobody" {
		return nil
	}
	account, err := user.LookupId(strconv.FormatUint(uid, 10))
	if err != nil || account.Username != name {
		return nil
	}
	for index := range conf.Bindings {
		if uint64(conf.Bindings[index].UID) == uid {
			return &conf.Bindings[index]
		}
	}
	return nil
}
func adminAuthorized(binding *desktopBinding, system string) bool {
	return os.Getuid() == 0 && os.Geteuid() == 0 && os.Getenv("SUDO_UID") == "" || binding != nil && binding.Admin && slices.Contains(binding.Systems, system)
}
func firmware(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/sbin/efibootmgr", args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("efibootmgr: %w: %.300s", err, out)
	}
	return string(out), nil
}
func nativeOuterLock() (*os.File, error) {
	if err := nativegate.CheckDirectory(nativeRoot); err != nil {
		return nil, err
	}
	file, err := os.Open(filepath.Join(nativeRoot, "Control"))
	if err != nil {
		return nil, err
	}
	if err = nativegate.CheckDirectory(file.Name()); err == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("another startup or storage operation is running, or control directory unavailable: %w", err)
	}
	return file, nil
}

func installedRepository() (string, error) {
	conf, err := readNativeConfig()
	if os.IsNotExist(err) {
		return layerSystemsDir, nil
	}
	return conf.SystemsDir, err
}
func knownNativeSystems(ctx context.Context) []cloudosruntime.SystemRecord {
	conf, err := readNativeConfig()
	if err != nil || disklayout.ValidateInstalled(ctx, nativeMounts, conf.Identity) != nil {
		return nil
	}
	manager := nativevhd.Manager{Root: nativeRoot}
	selection, err := manager.CurrentSelection(ctx)
	if err != nil || selection == nil {
		return nil
	}
	id := selection.SystemID
	return []cloudosruntime.SystemRecord{{ID: id, Name: id + "（本机缓存）", OSType: "windows", BootMode: "UEFI", MaterializationMode: "native-vhdx"}}
}
func importToRegisteredStore(ctx context.Context, id, path string) (cloudosruntime.SystemRecord, error) {
	conf, err := readNativeConfig()
	if os.IsNotExist(err) {
		return cloudosruntime.ImportMediaImage(ctx, id, path, layerSystemsDir)
	}
	if err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	if err := disklayout.ValidateInstalled(ctx, nativeMounts, conf.Identity); err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	lock, err := nativeOuterLock()
	if err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	defer lock.Close()
	if err := nativegate.CheckDirectory(conf.SystemsDir); err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	if conf.SystemsDir != layerSystemsDir {
		var root, repo syscall.Stat_t
		if err := syscall.Stat("/", &root); err != nil {
			return cloudosruntime.SystemRecord{}, err
		}
		if err := syscall.Stat(conf.SystemsDir, &repo); err != nil || repo.Dev == root.Dev {
			return cloudosruntime.SystemRecord{}, errors.New("已登记的外部仓库未挂载，不会退回写系统分区")
		}
	}
	return cloudosruntime.ImportMediaWithBudget(ctx, id, path, conf.SystemsDir, 12<<30, func(path string) (uint64, error) {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(path, &stat); err != nil {
			return 0, err
		}
		if stat.Bsize <= 0 || stat.Bavail > ^uint64(0)/uint64(stat.Bsize) {
			return 0, errors.New("invalid repository free space")
		}
		return stat.Bavail * uint64(stat.Bsize), nil
	})
}
func hashActive(ctx context.Context, path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("active is not a regular child file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return "", errors.New("active file changed during open")
	}
	hash := sha256.New()
	buffer := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		size, err := file.Read(buffer)
		hash.Write(buffer[:size])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	end, err := os.Lstat(path)
	if err != nil || !os.SameFile(st, end) || st.Size() != end.Size() || st.ModTime() != end.ModTime() {
		return "", errors.New("active file changed during read")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type offlineReceipt struct {
	Protocol int    `json:"protocol"`
	Cache    string `json:"cache_partuuid"`
	Active   string `json:"active_path"`
	SHA      string `json:"active_sha256"`
}

func leasePath() string { return filepath.Join(nativeRoot, "Control", "windows-session.pending") }
func checkOffline(ctx context.Context, cacheID string) error {
	if st, err := os.Lstat(leasePath()); os.IsNotExist(err) {
		return nil
	} else if err != nil || !st.Mode().IsRegular() {
		return errors.New("invalid Windows session marker")
	}
	data, err := nativegate.ReadFile(filepath.Join(nativeRoot, "Control", "offline-receipt.json"), 4096)
	if err != nil {
		return errors.New("上次 Windows 会话尚未证实已完整关机；请用 WinPE 核对脱机子盘，不覆盖旧工作盘。")
	}
	var r offlineReceipt
	if err := nativegate.StrictJSON(data, &r); err != nil || r.Protocol != 1 || r.Cache != cacheID || r.Active != vhdxprep.ActivePath {
		return errors.New("invalid offline proof")
	}
	digest, err := hashActive(ctx, filepath.Join(nativeRoot, "Boot", "active.vhdx"))
	if err != nil || digest != r.SHA {
		return errors.New("offline proof does not match this active child")
	}
	return nil
}
func clearLease() error {
	if err := os.Remove(leasePath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nativegate.SyncDir(filepath.Dir(leasePath()))
}
func startLease() error {
	dir := filepath.Dir(leasePath())
	if err := os.Remove(filepath.Join(dir, "offline-receipt.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(leasePath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, time.Now().UTC().Format(time.RFC3339))
	return errors.Join(err, file.Sync(), file.Close(), nativegate.SyncDir(dir))
}

func nativeInstalled(ctx context.Context, command string, request nativeRequest) (any, error) {
	reply := nativeReply{SystemID: request.SystemID, Role: request.Role, Version: request.Version, DataState: "unavailable", Status: "unconfigured"}
	failure := func(status string, err error) (any, error) {
		reply.Ready = false
		reply.Status = status
		reply.Reason = err.Error()
		if command == "native-status" {
			return reply, nil
		}
		return nil, err
	}
	conf, err := readNativeConfig()
	if err != nil {
		return failure("unconfigured", fmt.Errorf("尚未登记单盘终端或登记无效：%w", err))
	}
	binding := callerBinding(conf)
	if requiresNativeMaintenance(command, request.Role) && !adminAuthorized(binding, request.SystemID) {
		return failure("forbidden", errors.New("此操作需要有权维护该系统的本机身份；界面角色不授予权限。"))
	}
	if err = disklayout.ValidateInstalled(ctx, nativeMounts, conf.Identity); err != nil {
		return failure("layout-unverified", err)
	}
	lock, err := nativeOuterLock()
	if err != nil {
		return failure("storage-busy", err)
	}
	defer lock.Close()
	return nativeUnderLock(ctx, command, request, conf, binding)
}

func nativeUnderLock(ctx context.Context, command string, request nativeRequest, conf nativeConfig, binding *desktopBinding) (any, error) {
	var err error
	reply := nativeReply{SystemID: request.SystemID, Role: request.Role, Version: request.Version, DataState: "unavailable", Status: "unconfigured"}
	failure := func(status string, err error) (any, error) {
		reply.Ready = false
		reply.Status = status
		reply.Reason = err.Error()
		if command == "native-status" {
			return reply, nil
		}
		return nil, err
	}
	key, keyErr := hex.DecodeString(conf.HandoffKey)
	personal := binding != nil && keyErr == nil && len(key) == 32 && !bytes.Equal(key, make([]byte, 32)) && (command == "native-data-create" || request.Role == "user" && slices.Contains(binding.Systems, request.SystemID))
	owner := userdisk.Owner{}
	if personal {
		owner = userdisk.Owner{ID: binding.Owner, WindowsSID: binding.SID}
	}
	disks := userdisk.Manager{Root: nativeRoot, RegistryRoot: nativeRegistry, ReserveBytes: 88 << 30}
	manager := nativevhd.Manager{Root: nativeRoot}
	var data userdisk.Status
	if personal {
		data, err = disks.Status(ctx, owner)
		if err != nil {
			reply.DataState = "error"
		} else {
			reply.DataState = string(data.State)
			reply.DataSize = uint64(data.CapacityBytes) >> 30
		}
	}
	if command == "native-start" {
		if err := nativegate.ReplacePending(nativeRoot, nil); err != nil {
			return failure("stale-handoff", err)
		}
	}
	if command == "native-data-create" {
		if !personal {
			return failure("identity-unavailable", errors.New("当前没有已验证的个人用户绑定；共享 kiosk 账号不能创建个人盘。"))
		}
		current, err := manager.Status(ctx, nativevhd.Selection{})
		if err != nil {
			return failure("cache-unverified", err)
		}
		if current.Active {
			disks.ReserveBytes = int64(current.WorkingGrowthBytes) + 16<<30
		}
		data, err = disks.Create(ctx, owner, int64(request.SizeGB)<<30)
		if err != nil {
			return failure("data-create-failed", err)
		}
		reply.Status = "data-created"
		reply.DataState = string(data.State)
		reply.DataSize = uint64(data.CapacityBytes) >> 30
		return reply, nil
	}
	commitments, err := disks.Commitments(ctx)
	if err != nil && command != "native-start" && command != "native-status" {
		return failure("quota-unverified", err)
	}
	quotaUnknown := err != nil
	if !quotaUnknown {
		manager.OtherReservedBytes = uint64(commitments)
	}
	selection := nativevhd.Selection{SystemID: request.SystemID, Version: request.Version, Role: request.Role}
	lookup := layerstore.Request{SystemsDir: conf.SystemsDir, SystemID: request.SystemID, Version: request.Version, Role: request.Role}
	if command == "native-prepare" || command == "native-reset" {
		_, journalErr := manager.CurrentSelection(ctx)
		if errors.Is(journalErr, nativevhd.ErrRecoveryPending) {
			if _, leaseErr := os.Lstat(leasePath()); !os.IsNotExist(leaseErr) {
				return failure("offline-proof-required", errors.New("工作盘事务与未确认的 Windows 会话同时存在；请离线检查，不重放写入。"))
			}
			if _, err := manager.Recover(ctx); err != nil {
				return failure("recovery-pending", err)
			}
		}
	}
	if selection.Version == "" {
		current, err := manager.CurrentSelection(ctx)
		if err != nil {
			return failure("cache-unverified", err)
		}
		if current != nil && current.SystemID == selection.SystemID {
			selection.Version = current.Version
		} else {
			selection.Version = "initial"
		}
	}
	inspect := manager.Status
	if command == "native-start" || command == "native-publish" || command == "native-snapshot" {
		inspect = manager.Verify
	}
	state, err := inspect(ctx, selection)
	if err != nil {
		return failure("cache-unverified", err)
	}
	reply.Version = selection.Version
	reply.BaseKey = selection.BaseKey()
	if command == "native-prepare" || command == "native-reset" || command == "native-snapshot" || command == "native-publish" {
		if _, leaseErr := os.Lstat(leasePath()); !os.IsNotExist(leaseErr) {
			if err := nativegate.Check(ctx, conf.Identity.ESPPARTUUID, conf.CloudBoot, conf.WindowsBoot, firmware); err != nil {
				return failure("boot-selection-pending", err)
			}
		}
		if err := checkOffline(ctx, conf.Identity.CachePARTUUID); err != nil {
			return failure("offline-proof-required", err)
		}
		if err := clearLease(); err != nil {
			return failure("storage-error", err)
		}
	}
	switch command {
	case "native-prepare":
		if state.Cached && request.Version != "" {
			state, err = manager.Select(ctx, selection)
		} else {
			err = layerstore.WithPublishedImage(ctx, lookup, func(image layerstore.PublishedImage) error {
				selection.Version = image.Version
				reply.Versions = image.Versions
				var prepErr error
				state, prepErr = manager.Prepare(ctx, selection, image.Path)
				return prepErr
			})
			if errors.Is(err, os.ErrNotExist) && state.Cached {
				state, err = manager.Select(ctx, state.Selection)
			}
		}
	case "native-reset":
		state, err = manager.Reset(ctx, selection)
	case "native-snapshot", "native-publish":
		if !state.Active {
			return failure("not-active", errors.New("只能发布当前已脱机的管理员桌面"))
		}
		versions, err := nativeExport(ctx, conf, request, state, command == "native-publish")
		if err != nil {
			return failure("export-required", err)
		}
		reply.Status = "snapshot-saved"
		if command == "native-publish" {
			reply.Status = "version-published"
		}
		reply.Versions = versions
		return reply, nil
	case "native-status":
		reply.Versions, _ = layerstore.NativeVersions(ctx, lookup)
	}
	if err != nil {
		return failure("cache-operation-failed", err)
	}
	reply.Version = selection.Version
	reply.BaseKey = selection.BaseKey()
	if !state.Active {
		reply.Status = "not-prepared"
		reply.Reason = "此桌面版本和角色尚未准备为活动子盘。"
		if command == "native-start" {
			return nil, errors.New(reply.Reason)
		}
		return reply, nil
	}
	reply.Status = "needs-winpe"
	validate := func() error {
		if command == "native-start" && !state.Verified {
			return errors.New("活动子盘和固定父盘未通过完整校验")
		}
		if err := nativegate.VerifyReceipt(nativeMounts.ESP, nativeRoot, conf.Identity.ESPPARTUUID, conf.Identity.CachePARTUUID); err != nil {
			return err
		}
		if err := nativegate.Check(ctx, conf.Identity.ESPPARTUUID, conf.CloudBoot, conf.WindowsBoot, firmware); err != nil {
			return err
		}
		budget, err := manager.Budget(ctx)
		if err != nil {
			return err
		}
		if budget.ShortfallBytes != 0 {
			return errors.New("启动工作盘增长空间或分页保留空间不足")
		}
		return nil
	}
	if err := validate(); err != nil {
		reply.Reason = err.Error()
		if command == "native-start" {
			return nil, err
		}
		return reply, nil
	}
	reply.Ready = true
	reply.Status = "ready"
	if command != "native-start" {
		return reply, nil
	}
	if conf.RestoreGuest && selection.Role == "guest" {
		if err := checkOffline(ctx, conf.Identity.CachePARTUUID); err != nil {
			return failure("offline-proof-required", err)
		}
	}
	if err := clearLease(); err != nil {
		return failure("storage-error", err)
	}
	if conf.RestoreGuest && selection.Role == "guest" {
		if quotaUnknown {
			return failure("quota-unverified", errors.New("无法核验个人盘配额，不执行自动还原"))
		}
		if _, err := manager.Reset(ctx, selection); err != nil {
			return failure("reset-failed", err)
		}
	}
	if personal && reply.DataState == "available" {
		now := time.Now()
		packet, err := vhdhandoff.Encode(vhdhandoff.Claim{CachePARTUUID: conf.Identity.CachePARTUUID, OwnerID: owner.ID, WindowsSID: owner.WindowsSID, DiskID: data.ID, DataPARTUUID: data.GPTPartitionID, Nonce: vhdhandoff.NewNonce(), ExpiresUnix: now.Add(vhdhandoff.MaxLifetime).Unix()}, key, now)
		if err == nil {
			err = nativegate.ReplacePending(nativeRoot, packet)
		}
		if err != nil {
			if erase := nativegate.ReplacePending(nativeRoot, nil); erase != nil {
				return failure("stale-handoff", erase)
			}
			reply.DataState = "error"
		}
	}
	if err := startLease(); err != nil {
		return nil, errors.Join(err, nativegate.ReplacePending(nativeRoot, nil))
	}
	next, err := nativegate.Schedule(ctx, conf.Identity.ESPPARTUUID, conf.CloudBoot, conf.WindowsBoot, firmware)
	if err != nil {
		return nil, errors.Join(err, nativegate.ReplacePending(nativeRoot, nil))
	}
	reply.BootNext = next
	reply.Status = "boot-scheduled"
	reply.Reason = "已回读一次性 Windows BootNext；默认入口仍为 CloudOS。"
	return reply, nil
}

func nativeExport(ctx context.Context, conf nativeConfig, req nativeRequest, state nativevhd.Status, publish bool) ([]string, error) {
	base := filepath.Join(nativeRoot, "Export", req.Name)
	raw := filepath.Join(base, "view.raw")
	payload, err := nativegate.ReadFile(filepath.Join(base, "receipt.json"), 8192)
	if err != nil {
		return nil, fmt.Errorf("请先在 WinPE 导出同名的管理员子盘完整视图：%w", err)
	}
	var receipt struct {
		Protocol int    `json:"protocol"`
		System   string `json:"system_id"`
		Version  string `json:"version"`
		Role     string `json:"role"`
		Name     string `json:"name"`
		Cache    string `json:"cache_partuuid"`
		Active   string `json:"active_sha256"`
		Raw      string `json:"raw_sha256"`
		Size     uint64 `json:"virtual_bytes"`
	}
	if err := nativegate.StrictJSON(payload, &receipt); err != nil {
		return nil, err
	}
	if receipt.Protocol != 1 || receipt.System != req.SystemID || receipt.Version != req.Version || receipt.Role != "admin" || receipt.Name != req.Name || receipt.Cache != conf.Identity.CachePARTUUID || receipt.Size != state.VirtualSize {
		return nil, errors.New("WinPE export is not associated with this active administrator version")
	}
	digest, err := hashActive(ctx, state.ActivePath)
	if err != nil || digest != receipt.Active {
		return nil, errors.New("active administrator child has changed since WinPE export")
	}
	return layerstore.PublishNative(ctx, layerstore.Request{SystemsDir: conf.SystemsDir, SystemID: req.SystemID, Version: req.Version, Role: "admin", NewVersion: req.Name}, raw, receipt.Raw, publish)
}

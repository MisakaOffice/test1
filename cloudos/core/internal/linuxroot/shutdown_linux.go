package linuxroot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const exitrd = "/run/initramfs"
const loopGetStatus64 = 0x4c05
const loopClearFD = 0x4c01

var loopNode = regexp.MustCompile(`^/dev/loop[0-9]+$`)
var movedRepo = regexp.MustCompile(`^/oldroot/run/shutdown/mounts/[0-9a-f]{16}$`)
var blockID = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

type exitMount struct{ device, root, target, fs, source, options string }
type exitState struct {
	Pool, Loop, LoopDevice     string
	BackDev, BackIno           uint64
	CachePool, CachePartUUID   string `json:",omitempty"`
	UpperLoop, UpperLoopDevice string `json:",omitempty"`
	UpperBackDev, UpperBackIno uint64 `json:",omitempty"`
	DataLoop, DataLoopDevice   string `json:",omitempty"`
	DataBackDev, DataBackIno   uint64 `json:",omitempty"`
}
type loopInfo struct {
	Device, Inode, Rdev, Offset, Size   uint64
	Number, EncryptType, KeySize, Flags uint32
	Name, Crypt                         [64]byte
	Key                                 [32]byte
	Init                                [2]uint64
}

func exitMounts() (map[string]exitMount, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	result := map[string]exitMount{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		pre, post := strings.Fields(left), strings.Fields(right)
		if !ok || len(pre) < 6 || len(post) < 3 {
			return nil, errors.New("invalid mountinfo")
		}
		result[pre[4]] = exitMount{pre[2], pre[3], pre[4], post[0], post[1], post[2]}
	}
	return result, nil
}

func exitSelection() (selection, error) {
	data, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return selection{}, err
	}
	return shutdownSelection(string(data))
}

func loopStatus(file *os.File) (loopInfo, error) {
	var info loopInfo
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), loopGetStatus64, uintptr(unsafe.Pointer(&info)))
	if errno != 0 {
		return info, errno
	}
	return info, nil
}

func poolIdentity(device, guid string) error {
	if !blockID.MatchString(device) {
		return errors.New("invalid block device identity")
	}
	name := "/sys/dev/block/" + device
	if _, err := os.Stat(name + "/partition"); err != nil {
		return err
	}
	link, err := os.Stat("/dev/disk/by-partuuid/" + guid)
	if err != nil {
		return err
	}
	dev, err := os.Stat("/dev/block/" + device)
	if err != nil {
		return err
	}
	if link.Mode()&os.ModeDevice == 0 || link.Sys().(*syscall.Stat_t).Rdev != dev.Sys().(*syscall.Stat_t).Rdev {
		return errors.New("pool PARTUUID mismatch")
	}
	partition, err := filepath.EvalSymlinks(name)
	if err != nil {
		return err
	}
	disks, err := os.ReadDir("/sys/block")
	if err != nil {
		return err
	}
	havePool := false
	subsystem := func(dir string) string {
		bus, _ := filepath.EvalSymlinks(filepath.Join(dir, "subsystem"))
		return bus
	}
	for _, disk := range disks {
		dir, err := filepath.EvalSymlinks("/sys/block/" + disk.Name())
		if err != nil {
			return err
		}
		if dir == filepath.Dir(partition) {
			if usbTransport(dir, subsystem) {
				return errors.New("refusing a Linux system pool hosted on USB")
			}
			havePool = true
			continue
		}
		if strings.HasPrefix(dir, "/sys/devices/virtual/") {
			continue
		}
		if usbTransport(dir, subsystem) {
			continue
		}
		kind, err := os.ReadFile(filepath.Join(dir, "device/type"))
		if err == nil && strings.TrimSpace(string(kind)) == "5" {
			continue
		}
		return fmt.Errorf("unexpected additional disk %s", disk.Name())
	}
	if !havePool {
		return errors.New("pool is not on the single physical disk")
	}
	return nil
}

func writeExitrdMountDropIn(unitMountName string) error {
	unitDir := "/run/systemd/system/" + unitMountName + ".mount.d"
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		return err
	}
	drop, err := os.OpenFile(unitDir+"/90-cloudos-exitrd.conf", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = drop.WriteString("[Unit]\nDefaultDependencies=no\n")
	err = errors.Join(err, drop.Close())
	if err != nil {
		_ = os.Remove(drop.Name())
	}
	return err
}

func matchesWritableImage(loop loopInfo, name string) bool {
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || loop.Flags&1 != 0 || loop.Offset != 0 || loop.Size != 0 {
		return false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Nlink == 1 && loop.Device == uint64(stat.Dev) && loop.Inode == stat.Ino
}

func detachLoopAndWait(loopDev string, device, inode uint64) error {
	if !loopNode.MatchString(loopDev) {
		return errors.New("unexpected loop device")
	}
	f, err := os.Open(loopDev)
	if err != nil {
		return err
	}
	info, err := loopStatus(f)
	if errors.Is(err, syscall.ENXIO) {
		return f.Close()
	}
	if err != nil || info.Device != device || info.Inode != inode || info.Offset != 0 || info.Size != 0 {
		return errors.Join(errors.New("loop backing changed before detach"), err, f.Close())
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), loopClearFD, 0)
	closeErr := f.Close()
	if errno != 0 && errno != syscall.ENXIO {
		return errno
	}
	if closeErr != nil {
		return closeErr
	}
	backing := "/sys/class/block/" + filepath.Base(loopDev) + "/loop/backing_file"
	var statErr error
	for attempt := 0; attempt < 100; attempt++ {
		_, statErr = os.Stat(backing)
		if os.IsNotExist(statErr) {
			return nil
		}
		if statErr != nil {
			return statErr
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("loop still attached: " + loopDev)
}

func PrepareShutdown() (result error) {
	choice, err := exitSelection()
	if err != nil {
		return err
	}
	marker, err := os.ReadFile("/run/cloudos-instance")
	if err != nil {
		return err
	}
	if string(marker) != fmt.Sprintf("id=%s\nslot=%s\nmode=%s\n", choice.instance, choice.slot, choice.mode) {
		return errors.New("instance marker mismatch")
	}
	mounts, err := exitMounts()
	if err != nil {
		return err
	}
	root, repo, lower := mounts["/root"], mounts[workspace+"/repo"], mounts[workspace+"/lower"]
	if root.fs != "overlay" || root.root != "/" || !shutdownOverlay(choice, root.options) || repo.fs != "ext4" || repo.root != "/" || lower.fs != "ext4" || lower.root != "/" || !loopNode.MatchString(lower.source) || mounts["/run"].fs != "tmpfs" {
		return errors.New("unexpected initrd mount topology")
	}
	if err = poolIdentity(repo.device, choice.host); err != nil {
		return err
	}

	var cachePartUUID string
	if rawCP, cpErr := os.ReadFile(workspace + "/cache-partuuid"); cpErr == nil {
		cachePartUUID = strings.TrimSpace(string(rawCP))
		if !guid.MatchString(cachePartUUID) || strings.Trim(cachePartUUID, "0-") == "" {
			return errors.New("invalid recorded WINCACHE PARTUUID")
		}
	}

	imagePath := filepath.Join(workspace, "repo", choice.directory(), "root.ext4")
	dataDiskID, receiptCache, err := choice.storageReceipt(filepath.Dir(filepath.Dir(imagePath)))
	if err != nil || receiptCache != cachePartUUID {
		return errors.Join(errors.New("shutdown storage binding mismatch"), err)
	}
	var cacheDevice string
	if cachePartUUID != "" {
		cm, hasCache := mounts[workspace+"/cache"]
		if !hasCache || cm.fs != "ntfs3" || cm.root != "/" {
			return errors.New("unexpected WINCACHE initrd mount topology")
		}
		if err := poolIdentity(cm.device, cachePartUUID); err != nil {
			return err
		}
		cacheDevice = cm.device
		imagePath, err = privateImagePath(workspace+"/cache", choice.cacheImage())
		if err != nil {
			return err
		}
	} else {
		if _, hasCache := mounts[workspace+"/cache"]; hasCache {
			return errors.New("unexpected unrecorded cache mount")
		}
	}

	image, err := os.Lstat(imagePath)
	if err != nil {
		return err
	}
	stat := image.Sys().(*syscall.Stat_t)
	if !image.Mode().IsRegular() || stat.Nlink != 1 || stat.Uid != 0 || image.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe shutdown root image")
	}
	lf, err := os.Open(lower.source)
	if err != nil {
		return err
	}
	defer lf.Close()
	info, err := loopStatus(lf)
	if err != nil {
		return err
	}
	if info.Device != uint64(stat.Dev) || info.Inode != stat.Ino || info.Flags&1 == 0 || info.Offset != 0 || info.Size != 0 {
		return errors.New("loop identity mismatch")
	}
	if _, ok := mounts[exitrd]; ok {
		return errors.New("exitrd already mounted")
	}
	existing, err := os.ReadDir(exitrd)
	if err != nil {
		return err
	}
	for _, item := range existing {
		if item.Name() == "shutdown" {
			return errors.New("distribution already owns shutdown")
		}
	}
	if err = privateDir(exitrd, false); err != nil {
		return err
	}
	if err = syscall.Mount("cloudos-exitrd", exitrd, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0700,size=16m"); err != nil {
		return err
	}
	defer func() {
		if result != nil {
			_ = syscall.Unmount(exitrd, 0)
		}
	}()
	for _, dir := range []string{"dev", "proc", "sys", "run", "oldroot"} {
		if err = os.Mkdir(exitrd+"/"+dir, 0755); err != nil {
			return err
		}
	}
	state := exitState{
		Pool:          repo.device,
		Loop:          lower.source,
		LoopDevice:    lower.device,
		BackDev:       info.Device,
		BackIno:       info.Inode,
		CachePool:     cacheDevice,
		CachePartUUID: cachePartUUID,
	}
	um, hasUpper := mounts[workspace+"/uppermnt"]
	if hasUpper != (cachePartUUID != "" && choice.mode == "persist") || hasUpper != matchOverlayUpper(workspace+"/uppermnt", root.options) {
		return errors.New("unexpected working-layer binding")
	}
	if hasUpper {
		if um.fs != "ext4" || um.root != "/" || !loopNode.MatchString(um.source) {
			return errors.New("unexpected working-layer loop mount")
		}
		uf, err := os.Open(um.source)
		if err != nil {
			return err
		}
		defer uf.Close()
		uInfo, err := loopStatus(uf)
		if err != nil {
			return err
		}
		matched := false
		for _, draft := range []bool{false, true} {
			name, err := privateImagePath(workspace+"/cache", choice.cacheLayer(draft))
			if err == nil && matchesWritableImage(uInfo, name) {
				matched = true
				break
			}
		}
		if !matched {
			return errors.New("working layer does not belong to selected instance")
		}
		state.UpperLoop, state.UpperLoopDevice, state.UpperBackDev, state.UpperBackIno = um.source, um.device, uInfo.Device, uInfo.Inode
	}
	dm, hasData := mounts["/root/mnt/cloudos-data"]
	if hasData != (dataDiskID != "") {
		return errors.New("unexpected personal disk binding")
	}
	if hasData {
		if dm.fs != "ext4" || dm.root != "/" || !loopNode.MatchString(dm.source) {
			return errors.New("unexpected personal data disk mount")
		}
		df, err := os.Open(dm.source)
		if err != nil {
			return err
		}
		defer df.Close()
		dInfo, err := loopStatus(df)
		if err != nil {
			return err
		}
		name, err := personalImagePath(dataDiskID, cachePartUUID != "")
		if err != nil || !matchesWritableImage(dInfo, name) {
			return errors.Join(errors.New("personal disk loop identity mismatch"), err)
		}
		state.DataLoop, state.DataLoopDevice, state.DataBackDev, state.DataBackIno = dm.source, dm.device, dInfo.Device, dInfo.Inode
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err = os.WriteFile(exitrd+"/cloudos-state", data, 0400); err != nil {
		return err
	}
	source, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer source.Close()
	dest, err := os.OpenFile(exitrd+"/shutdown", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(dest, source)
	if err = errors.Join(err, dest.Close()); err != nil {
		return err
	}
	dropUnits := []string{`run-cloudos\x2droot-repo`}
	if cacheDevice != "" {
		dropUnits = append(dropUnits, `run-cloudos\x2droot-cache`)
	}
	if state.UpperLoop != "" {
		dropUnits = append(dropUnits, `run-cloudos\x2droot-uppermnt`)
	}
	for _, u := range dropUnits {
		if err := writeExitrdMountDropIn(u); err != nil {
			return err
		}
	}
	return nil
}

func finishStorage(choice selection, state exitState) error {
	mounts, err := exitMounts()
	if err != nil {
		return err
	}
	old := mounts["/oldroot"]
	if mounts["/"].fs != "tmpfs" || mounts["/"].source != "cloudos-exitrd" || old.fs != "overlay" || old.root != "/" || !shutdownOverlay(choice, old.options) || !loopNode.MatchString(state.Loop) {
		return errors.New("not the prepared pivot")
	}
	if err = poolIdentity(state.Pool, choice.host); err != nil {
		return err
	}
	if state.CachePool != "" {
		if err = poolIdentity(state.CachePool, state.CachePartUUID); err != nil {
			return err
		}
	}
	loopDev, err := os.ReadFile("/sys/class/block/" + filepath.Base(state.Loop) + "/dev")
	if err != nil || strings.TrimSpace(string(loopDev)) != state.LoopDevice {
		return errors.New("loop dev_t changed")
	}
	lf, err := os.Open(state.Loop)
	if err != nil {
		return err
	}
	info, err := loopStatus(lf)
	_ = lf.Close()
	if err != nil {
		return err
	}
	if info.Device != state.BackDev || info.Inode != state.BackIno || info.Flags&1 == 0 {
		return errors.New("loop was reassigned")
	}

	var pool, cacheMnt, upperMnt string
	for target, mount := range mounts {
		switch {
		case mount.device == state.Pool:
			if pool != "" || mount.fs != "ext4" || mount.root != "/" || !(target == "/oldroot"+workspace+"/repo" || movedRepo.MatchString(target)) {
				return fmt.Errorf("unexpected pool mount %s", target)
			}
			pool = target
		case state.CachePool != "" && mount.device == state.CachePool:
			if cacheMnt != "" || mount.fs != "ntfs3" || mount.root != "/" || !(target == "/oldroot"+workspace+"/cache" || movedRepo.MatchString(target)) {
				return fmt.Errorf("unexpected WINCACHE mount %s", target)
			}
			cacheMnt = target
		case state.UpperLoopDevice != "" && mount.device == state.UpperLoopDevice:
			if upperMnt != "" || mount.fs != "ext4" || mount.root != "/" || !(target == "/oldroot"+workspace+"/uppermnt" || movedRepo.MatchString(target)) {
				return fmt.Errorf("unexpected upper loop mount %s", target)
			}
			upperMnt = target
		}
	}
	if pool == "" && state.CachePool == "" {
		return errors.New("pool mount missing")
	}
	if state.CachePool != "" && cacheMnt == "" {
		return errors.New("WINCACHE mount missing")
	}

	var layers []string
	for _, m := range mounts {
		if !strings.HasPrefix(m.target, "/oldroot/") {
			continue
		}
		if m.device == state.Pool || (state.CachePool != "" && m.device == state.CachePool) || (state.UpperLoopDevice != "" && m.device == state.UpperLoopDevice) {
			continue
		}
		switch {
		case m.fs == "ext4" && m.device == state.LoopDevice && m.root == "/" && (m.target == "/oldroot"+workspace+"/lower" || movedRepo.MatchString(m.target)):
			layers = append(layers, m.target)
		case m.fs == "tmpfs" && m.target == "/oldroot"+workspace+"/ram" && choice.mode == "restore":
			layers = append(layers, m.target)
		case state.DataLoop != "" && m.fs == "ext4" && m.device == state.DataLoopDevice && (m.target == "/oldroot/mnt/cloudos-data" || movedRepo.MatchString(m.target)):
			layers = append(layers, m.target)
		case apiMount(m):
		default:
			return fmt.Errorf("unexpected mount %s (%s)", m.target, m.fs)
		}
	}
	slices.Sort(layers)
	for _, layer := range layers {
		if err = syscall.Unmount(layer, 0); err != nil {
			return err
		}
	}

	if pool != "" {
		if err = os.Mkdir("/pool", 0700); err != nil {
			return err
		}
		if err = syscall.Mount(pool, "/pool", "", syscall.MS_MOVE, ""); err != nil {
			return err
		}
	}
	if cacheMnt != "" {
		if err = os.Mkdir("/cache", 0700); err != nil {
			return err
		}
		if err = syscall.Mount(cacheMnt, "/cache", "", syscall.MS_MOVE, ""); err != nil {
			return err
		}
	}
	if upperMnt != "" {
		if err = os.Mkdir("/uppermnt", 0700); err != nil {
			return err
		}
		if err = syscall.Mount(upperMnt, "/uppermnt", "", syscall.MS_MOVE, ""); err != nil {
			return err
		}
	}

	for _, dir := range []string{"/oldroot/run", "/oldroot/dev", "/oldroot/sys", "/oldroot/proc"} {
		if _, ok := mounts[dir]; ok {
			if err = syscall.Unmount(dir, syscall.MNT_DETACH); err != nil {
				return err
			}
		}
	}
	if err = syscall.Unmount("/oldroot", 0); err != nil {
		return fmt.Errorf("umount oldroot: %w", err)
	}
	if upperMnt != "" {
		if err = syscall.Unmount("/uppermnt", 0); err != nil {
			return fmt.Errorf("umount uppermnt: %w", err)
		}
	}
	if state.UpperLoop != "" {
		if err = detachLoopAndWait(state.UpperLoop, state.UpperBackDev, state.UpperBackIno); err != nil {
			return err
		}
	}
	if state.DataLoop != "" {
		if err = detachLoopAndWait(state.DataLoop, state.DataBackDev, state.DataBackIno); err != nil {
			return err
		}
	}
	if err = detachLoopAndWait(state.Loop, state.BackDev, state.BackIno); err != nil {
		return err
	}
	if cacheMnt != "" {
		if err = syscall.Unmount("/cache", 0); err != nil {
			return fmt.Errorf("umount WINCACHE: %w", err)
		}
	}
	if pool != "" {
		if err = syscall.Unmount("/pool", 0); err != nil {
			return fmt.Errorf("umount pool: %w", err)
		}
	}
	return requireClean("/dev/block/" + state.Pool)
}

func apiMount(m exitMount) bool {
	for _, dir := range []string{"/oldroot/run", "/oldroot/dev", "/oldroot/sys", "/oldroot/proc"} {
		if m.target == dir || strings.HasPrefix(m.target, dir+"/") {
			return slices.Contains([]string{"tmpfs", "devtmpfs", "devpts", "proc", "sysfs", "cgroup", "cgroup2", "securityfs", "pstore", "debugfs", "tracefs", "bpf", "mqueue", "configfs", "hugetlbfs", "fusectl", "binfmt_misc", "efivarfs"}, m.fs)
		}
	}
	return false
}

func Shutdown(verb string) error {
	commands := map[string]int{"poweroff": syscall.LINUX_REBOOT_CMD_POWER_OFF, "reboot": syscall.LINUX_REBOOT_CMD_RESTART, "halt": syscall.LINUX_REBOOT_CMD_HALT, "kexec": syscall.LINUX_REBOOT_CMD_KEXEC}
	command, ok := commands[verb]
	if !ok || os.Getpid() != 1 || os.Geteuid() != 0 {
		return errors.New("invalid exitrd invocation")
	}
	choice, err := exitSelection()
	if err != nil {
		return err
	}
	data, err := os.ReadFile("/cloudos-state")
	if err != nil {
		return err
	}
	var state exitState
	if err = json.Unmarshal(data, &state); err != nil {
		return err
	}
	console, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		console = os.Stderr
	} else {
		defer console.Close()
	}
	if err = finishStorage(choice, state); err != nil {
		fmt.Fprintln(console, "CLOUDOS_SHUTDOWN_REFUSED:", err)
	} else {
		fmt.Fprintln(console, "CLOUDOS_SHUTDOWN_CLEAN", verb, state.Pool, state.Loop)
	}
	syscall.Sync()
	err = syscall.Reboot(command)
	if verb == "kexec" && err != nil {
		return syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
	}
	return err
}

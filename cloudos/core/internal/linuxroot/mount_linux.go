package linuxroot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
)

const workspace = "/run/cloudos-root"

func requireClean(name string) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := CheckCleanExt4(file); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func tool(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %.512s", name, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func resolvePartition(ctx context.Context, id string) (string, error) {
	return resolvePartitionFS(ctx, id, "ext4")
}

func resolvePartitionFS(ctx context.Context, id, wantType string) (string, error) {
	entries, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return "", err
	}
	var found string
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join("/sys/class/block", entry.Name(), "partition")); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return "", err
		}
		dev := "/dev/" + entry.Name()
		cmd := exec.CommandContext(ctx, "blkid", "-p", "-o", "export", dev)
		raw, err := cmd.Output()
		if err != nil {
			var status *exec.ExitError
			if ctx.Err() == nil && errors.As(err, &status) && status.ExitCode() == 2 && len(raw) == 0 {
				continue
			}
			return "", fmt.Errorf("probe %s: %w", dev, err)
		}
		out := string(raw)
		properties := map[string]string{}
		for _, line := range strings.Split(out, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if ok {
				properties[k] = v
			}
		}
		if strings.EqualFold(properties["PART_ENTRY_UUID"], id) {
			if found != "" || properties["PART_ENTRY_SCHEME"] != "gpt" || properties["TYPE"] != wantType {
				return "", fmt.Errorf("ambiguous or unsupported %s partition for %s", wantType, id)
			}
			found = dev
		}
	}
	if found == "" {
		return "", fmt.Errorf("GPT %s partition %s not found", wantType, id)
	}
	return found, nil
}

func samePhysicalDisk(partDevA, partDevB string) error {
	sysA, err := filepath.EvalSymlinks("/sys/class/block/" + filepath.Base(partDevA))
	if err != nil {
		return err
	}
	sysB, err := filepath.EvalSymlinks("/sys/class/block/" + filepath.Base(partDevB))
	if err != nil {
		return err
	}
	if filepath.Dir(sysA) != filepath.Dir(sysB) {
		return errors.New("WINCACHE partition is not on the same physical disk as P3")
	}
	return nil
}

func privateDir(name string, create bool) error {
	if create {
		if err := os.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("unsafe image directory %s", name)
	}
	return nil
}

func privateImagePath(base, rel string) (string, error) {
	for part := range strings.SplitSeq(filepath.Dir(rel), "/") {
		base = filepath.Join(base, part)
		if err := privateDir(base, false); err != nil {
			return "", err
		}
	}
	return filepath.Join(base, filepath.Base(rel)), nil
}

func personalImagePath(dataDiskID string, cached bool) (string, error) {
	if cached {
		return privateImagePath(workspace+"/cache", filepath.Join(cachelayout.UserData, dataDiskID+".ext4"))
	}
	return privateImagePath(workspace+"/repo", filepath.Join("cloudos-userdata", dataDiskID+".ext4"))
}

func Mount(ctx context.Context) (result error) {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	choice, err := parseSelection(string(cmdline))
	if err != nil {
		return err
	}
	device, err := resolvePartition(ctx, choice.host)
	if err != nil {
		return err
	}
	if err := os.Mkdir(workspace, 0700); err != nil {
		return err
	}
	repo := workspace + "/repo"
	lower := workspace + "/lower"
	ram := workspace + "/ram"
	cache := workspace + "/cache"
	upperMnt := workspace + "/uppermnt"
	var mounts []string
	var loop, upperLoop, dataLoop string
	defer func() {
		if result != nil {
			for idx := len(mounts) - 1; idx >= 0; idx-- {
				syscall.Unmount(mounts[idx], 0)
			}
			if dataLoop != "" {
				_, _ = tool(ctx, "losetup", "-d", dataLoop)
			}
			if upperLoop != "" {
				_, _ = tool(ctx, "losetup", "-d", upperLoop)
			}
			if loop != "" {
				_, _ = tool(ctx, "losetup", "-d", loop)
			}
		}
	}()
	mount := func(src, dst, fs string, flags uintptr, data string) error {
		if err := syscall.Mount(src, dst, fs, flags, data); err != nil {
			return fmt.Errorf("mount %s on %s: %w", fs, dst, err)
		}
		mounts = append(mounts, dst)
		return nil
	}
	for _, name := range []string{repo, lower, ram} {
		if err := os.Mkdir(name, 0700); err != nil {
			return err
		}
	}
	flags := uintptr(syscall.MS_NODEV | syscall.MS_NOSUID | syscall.MS_NOEXEC)
	data := ""
	repoReadOnly := false
	if choice.mode == "restore" {
		if err := requireClean(device); err != nil {
			return err
		}
		flags |= syscall.MS_RDONLY
		data = "noload"
		repoReadOnly = true
	}
	if err := mount(device, repo, "ext4", flags, data); err != nil {
		return err
	}
	base := repo
	for _, part := range strings.Split(choice.directory(), "/") {
		base = filepath.Join(base, part)
		if err := privateDir(base, false); err != nil {
			return err
		}
	}
	dataDiskID, cachePartUUID, err := choice.storageReceipt(filepath.Dir(base))
	if err != nil {
		return err
	}

	var cacheDev string
	if cachePartUUID != "" {
		cacheDev, err = resolvePartitionFS(ctx, cachePartUUID, "ntfs")
		if err != nil {
			return err
		}
		if err := samePhysicalDisk(device, cacheDev); err != nil {
			return err
		}
		if err := os.Mkdir(cache, 0700); err != nil {
			return err
		}
		cFlags := uintptr(syscall.MS_NODEV | syscall.MS_NOSUID | syscall.MS_NOEXEC | syscall.MS_NOATIME)
		if choice.mode == "restore" && dataDiskID == "" {
			cFlags |= syscall.MS_RDONLY
		}
		if err := mount(cacheDev, cache, "ntfs3", cFlags, "uid=0,gid=0,fmask=0177,dmask=0077"); err != nil {
			return fmt.Errorf("mount WINCACHE ntfs3 (ensure Windows is fully shut down, not hibernated): %w", err)
		}
		if err := os.WriteFile(workspace+"/cache-partuuid", []byte(cachePartUUID+"\n"), 0400); err != nil {
			return err
		}
	}

	var dataImage string
	if dataDiskID != "" {
		if cachePartUUID == "" && repoReadOnly {
			if err := syscall.Unmount(repo, 0); err != nil {
				return err
			}
			mounts = mounts[:len(mounts)-1]
			if err := mount(device, repo, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC, ""); err != nil {
				return err
			}
		}
		dataImage, err = personalImagePath(dataDiskID, cachePartUUID != "")
		if err != nil {
			return err
		}
	}

	image := base + "/root.ext4"
	if cachePartUUID != "" {
		image, err = privateImagePath(cache, choice.cacheImage())
		if err != nil {
			return err
		}
	}
	info, err := os.Lstat(image)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || stat.Uid != 0 || stat.Nlink != 1 || info.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe instance root image")
	}
	if err := requireClean(image); err != nil {
		return err
	}
	loop, err = tool(ctx, "losetup", "--find", "--show", "--read-only", image)
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`^/dev/loop[0-9]+$`).MatchString(loop) {
		return errors.New("unexpected loop device")
	}
	if err := mount(loop, lower, "ext4", syscall.MS_RDONLY, "noload"); err != nil {
		return err
	}

	upperBase := ram
	if choice.mode == "restore" {
		if err := mount("tmpfs", ram, "tmpfs", 0, "mode=0700,size=40%"); err != nil {
			return err
		}
	} else {
		useDraft := false
		armedFile := filepath.Dir(base) + "/draft/armed"
		if armedSlot, armedErr := os.ReadFile(armedFile); armedErr == nil && strings.TrimSpace(string(armedSlot)) == choice.slot {
			if err := os.Remove(armedFile); err != nil {
				return err
			}
			useDraft = true
		}
		if cachePartUUID != "" {
			layerImage, err := privateImagePath(cache, choice.cacheLayer(useDraft))
			if err != nil {
				return err
			}
			lInfo, lErr := os.Lstat(layerImage)
			if lErr != nil {
				return fmt.Errorf("missing WINCACHE working-layer image %s: %w", layerImage, lErr)
			}
			lStat := lInfo.Sys().(*syscall.Stat_t)
			if !lInfo.Mode().IsRegular() || lStat.Uid != 0 || lStat.Nlink != 1 || lInfo.Mode().Perm()&0022 != 0 {
				return errors.New("unsafe WINCACHE working-layer image")
			}
			if err := requireClean(layerImage); err != nil {
				return err
			}
			upperLoop, err = tool(ctx, "losetup", "--find", "--show", layerImage)
			if err != nil {
				return err
			}
			if !regexp.MustCompile(`^/dev/loop[0-9]+$`).MatchString(upperLoop) {
				return errors.New("unexpected working-layer loop device")
			}
			if err := os.Mkdir(upperMnt, 0700); err != nil {
				return err
			}
			if err := mount(upperLoop, upperMnt, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
				return err
			}
			upperBase = upperMnt
			if useDraft {
				if err := prepareEmptyDraftForBinding(upperBase); err != nil {
					return err
				}
			}
		} else if useDraft {
			upperBase = filepath.Dir(base) + "/draft"
			if err := privateDir(upperBase, true); err != nil {
				return err
			}
			if err := prepareEmptyDraftForBinding(upperBase); err != nil {
				return err
			}
		} else {
			upperBase = filepath.Dir(base) + "/persistent"
			if err := privateDir(upperBase, true); err != nil {
				return err
			}
			upperBase += "/" + choice.slot
			if err := privateDir(upperBase, true); err != nil {
				return err
			}
		}
		identity := fmt.Sprintf("%s:%s:%s:%d:%d:%d:%d:%d:%d\n", choice.host, choice.instance, choice.slot, stat.Ino, stat.Size, stat.Ctim.Sec, stat.Ctim.Nsec, stat.Mtim.Sec, stat.Mtim.Nsec)
		if err := bindPersistentRoot(upperBase, identity); err != nil {
			return err
		}
	}
	for _, suffix := range []string{"upper", "work"} {
		if err := privateDir(upperBase+"/"+suffix, true); err != nil {
			return err
		}
	}
	lowerRoot, err := os.Stat(lower)
	if err != nil {
		return err
	}
	perm, err := rootPermissions(lowerRoot.Mode())
	if err != nil {
		return err
	}
	if err := os.Chmod(upperBase+"/upper", perm); err != nil {
		return err
	}
	if err := mount("overlay", "/root", "overlay", 0, "lowerdir="+lower+",upperdir="+upperBase+"/upper,workdir="+upperBase+"/work"); err != nil {
		return err
	}
	if dataDiskID != "" {
		dInfo, err := os.Lstat(dataImage)
		if err != nil {
			return err
		}
		dStat := dInfo.Sys().(*syscall.Stat_t)
		if !dInfo.Mode().IsRegular() || dStat.Uid != 0 || dStat.Nlink != 1 || dInfo.Mode().Perm()&0022 != 0 {
			return errors.New("unsafe personal data disk image")
		}
		if err := requireClean(dataImage); err != nil {
			return err
		}
		dataLoop, err = tool(ctx, "losetup", "--find", "--show", dataImage)
		if err != nil {
			return err
		}
		if !regexp.MustCompile(`^/dev/loop[0-9]+$`).MatchString(dataLoop) {
			return errors.New("unexpected data disk loop device")
		}
		if err := os.MkdirAll("/root/mnt/cloudos-data", 0755); err != nil {
			return err
		}
		if err := mount(dataLoop, "/root/mnt/cloudos-data", "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
			return err
		}
	}
	return os.WriteFile("/run/cloudos-instance", []byte(fmt.Sprintf("id=%s\nslot=%s\nmode=%s\n", choice.instance, choice.slot, choice.mode)), 0444)
}

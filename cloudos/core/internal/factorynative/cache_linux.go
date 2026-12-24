package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/cachelayout"
)

type cacheFiles struct {
	boot  *os.Root
	files [3]*os.File
	stats [3]os.FileInfo
}

func (files *cacheFiles) close() error {
	var result error
	for _, file := range files.files {
		if file != nil {
			result = errors.Join(result, file.Close())
		}
	}
	if files.boot != nil {
		result = errors.Join(result, files.boot.Close())
	}
	return result
}

func factoryDir(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil || !before.IsDir() {
		return nil, fmt.Errorf("expected non-symlink directory %s: %v", name, err)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.Join(fmt.Errorf("directory %s changed during open: %v", name, err), child.Close())
	}
	return child, nil
}

func openRegular(root *os.Root, name string, sizeLimit int64) (*os.File, os.FileInfo, error) {
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Size() < 1 || before.Size() > sizeLimit {
		return nil, nil, fmt.Errorf("%s is not an expected regular file: %v", name, err)
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !sameSnapshot(before, info) {
		return nil, nil, errors.Join(fmt.Errorf("%s changed during open: %v", name, err), file.Close())
	}
	return file, info, nil
}

func noAlternateType(path, name string, directory bool) error {
	return checkNTFSObjectType(path, name, directory, !directory && strings.HasSuffix(name, ".vhdx") && !numberedVersionName(name, "blank-"))
}

func checkNTFSObjectType(path, name string, directory, nativeImage bool) error {
	const superflags = 0x0400 | 0x4000
	data := make([]byte, 4)
	count, err := syscall.Getxattr(path+"/"+name, "system.ntfs_attrib", data)
	if err != nil || count != len(data) || le.Uint32(data)&superflags != 0 {
		return fmt.Errorf("%s has an unverifiable, encrypted or reparse NTFS attribute: %v", name, err)
	}
	if (le.Uint32(data)&0x10 != 0) != directory {
		return fmt.Errorf("unexpected NTFS directory flag on %s", name)
	}
	if nativeImage && le.Uint32(data)&(0x0200|0x0800) != 0 {
		return fmt.Errorf("%s is NTFS sparse or compressed and cannot be used for native Windows boot", name)
	}
	return nil
}

func openFactoryDirectory(point string) (*os.Root, error) {
	root, err := os.OpenRoot(point)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := noAlternateType(point, ".", true); err != nil {
		return nil, err
	}
	dir := root
	for name := range strings.SplitSeq(cachelayout.Systems, "/") {
		if err := noAlternateType(point, name, true); err != nil {
			return nil, err
		}
		child, err := factoryDir(dir, name)
		if err != nil {
			return nil, err
		}
		defer child.Close()
		dir = child
		point += "/" + name
	}
	if err := noAlternateType(point, cachelayout.FactoryDir, true); err != nil {
		return nil, err
	}
	return factoryDir(dir, cachelayout.FactoryDir)
}

func openFactoryFiles(point string, template bool) (_ *cacheFiles, resultErr error) {
	boot, err := openFactoryDirectory(point)
	if err != nil {
		return nil, err
	}
	files := &cacheFiles{boot: boot}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, files.close())
		}
	}()
	if err := restoreIdle(boot); err != nil {
		return nil, err
	}
	for index, name := range imageNames {
		limit := int64(maxVirtualSize + maxVirtualSize/64)
		if index == 2 {
			limit = maxTemplate
		}
		if err := noAlternateType(point+factoryCachePath, name, false); err != nil {
			return nil, err
		}
		if index == 2 && !template {
			info, err := boot.Lstat(name)
			if err != nil || !info.Mode().IsRegular() || info.Size() < 4*mib || info.Size() > limit {
				return nil, fmt.Errorf("%s is not an expected regular template: %v", name, err)
			}
			files.stats[index] = info
		} else {
			file, info, err := openRegular(boot, name, limit)
			if err != nil {
				return nil, err
			}
			files.files[index], files.stats[index] = file, info
		}
		info := files.stats[index]
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
			return nil, fmt.Errorf("%s must be a single-link file before factory operations", name)
		}
		for _, previous := range files.stats[:index] {
			if os.SameFile(previous, info) {
				return nil, errors.New("factory VHDX file identities alias")
			}
		}
	}
	return files, nil
}

func (files *cacheFiles) stable() error {
	for index, name := range imageNames {
		actual, err := files.boot.Lstat(name)
		if err != nil || !sameNTFSSnapshot(files.stats[index], actual) || !os.SameFile(files.stats[index], actual) {
			return fmt.Errorf("%s identity or metadata changed: %v", name, err)
		}
	}
	return nil
}

func (files *cacheFiles) chainSources() (sources [3]chainSource) {
	for index, file := range files.files {
		if file != nil {
			sources[index] = chainSource{Reader: file, Size: files.stats[index].Size()}
		}
	}
	return sources
}

func sameNTFSSnapshot(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return false
	}
	left, leftOK := before.Sys().(*syscall.Stat_t)
	right, rightOK := after.Sys().(*syscall.Stat_t)
	return leftOK && rightOK && left.Ino == right.Ino && left.Ctim == right.Ctim && left.Nlink == right.Nlink &&
		before.Size() == after.Size() && before.Mode() == after.Mode() && before.ModTime().Equal(after.ModTime())
}

func (host linuxHost) checkOuter(ctx context.Context, state identity, logBudget uint64) (uint16, error) {
	cache := state.disk.parts[3]
	if err := requireIdleCache(cache); err != nil {
		return 0, err
	}
	flags, err := checkNTFSDevice(ctx, host.registered, cache.path, ntfsIdentity{cacheLabel, state.disk.table.id, state.disk.table.parts[3].id}, logBudget)
	if err != nil {
		return 0, err
	}
	if flags == 0x0080 {
		if err := require0080Provenance(ctx); err != nil {
			return 0, err
		}
	}
	return flags, nil
}

func (host linuxHost) inspectCache(ctx context.Context, state identity, restore bool) (checked inspection, result error) {
	record, generation, err := host.loadSeal(state)
	if err != nil {
		return checked, err
	}
	cache := state.disk.parts[3]
	flags, err := host.checkOuter(ctx, state, outerQuickLogBytes)
	if err != nil {
		return checked, err
	}
	serial, refs, err := readCacheIdentity(ctx, cache)
	if err != nil || serial != record.CacheSerial {
		return checked, fmt.Errorf("WINCACHE NTFS identity differs from the seal: %v", err)
	}
	result = withCacheMount(ctx, cache, false, func(point string) (result error) {
		files, err := openFactoryFiles(point, restore)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, files.close()) }()
		if err := matchImmutableFiles(files, point, refs, record); err != nil {
			return err
		}
		chain, err := readFactoryChain(ctx, files.chainSources(), &record, restore)
		if err != nil {
			return err
		}
		if _, err := host.checkInner(ctx, chain, &record); err != nil {
			return err
		}
		checked = inspection{files: files.stats, flags: flags, seal: record, sealGeneration: generation}
		return files.stable()
	})
	return checked, result
}

func matchImmutableFiles(files *cacheFiles, point string, refs [2]ntfsReference, record sealRecord) error {
	actual, err := immutableFiles(files, point, refs)
	if err != nil {
		return err
	}
	for index, file := range actual {
		if err := record.Images[index].matchFile(file); err != nil {
			return fmt.Errorf("%s: %w", imageNames[index*2], err)
		}
	}
	return nil
}

func (host linuxHost) checkInner(ctx context.Context, chain factoryChain, seal *sealRecord) ([32]byte, error) {
	var expected [32]byte
	check := func(image *diskImage, part partition, budget uint64) error {
		view := io.NewSectionReader(image, int64(part.first*image.sector), int64(part.count*image.sector))
		return withReadOnlyNBD(ctx, view, image.sector, func(device string) error {
			_, err := checkNTFSDevice(ctx, host.registered, device, ntfsIdentity{label: "Windows"}, budget)
			return err
		})
	}
	budget := uint64(quickLogBytes)
	if seal == nil {
		budget = logMaxBytes
		part, digest, err := windowsVolume(chain.disks[0])
		if err == nil {
			err = check(chain.disks[0], part, budget)
		}
		if err != nil {
			return expected, fmt.Errorf("base inner Windows volume: %w", err)
		}
		expected = digest
	} else {
		expected = seal.Inner
	}
	part, digest, err := windowsVolume(chain.disks[1])
	if err != nil || digest != expected {
		return expected, fmt.Errorf("effective active Windows GPT or NTFS identity differs from the sealed base: %v", err)
	}
	if err := check(chain.disks[1], part, budget); err != nil {
		return expected, fmt.Errorf("active inner Windows NTFS: %w", err)
	}
	if chain.exhaustedActiveBudget() {
		return expected, maintenanceError(errors.New("active NTFS check exceeded the bounded VHDX read budget"))
	}
	return expected, nil
}

func (host linuxHost) restoreCache(ctx context.Context, state identity, checked inspection) (recovery string, result error) {
	if err := host.recheck(ctx, state); err != nil {
		return "", err
	}
	cache := state.disk.parts[3]
	flags, err := host.checkOuter(ctx, state, outerQuickLogBytes)
	if err != nil || flags != checked.flags {
		return "", fmt.Errorf("WINCACHE offline verdict changed before write mount: %v", err)
	}
	serial, refs, err := readCacheIdentity(ctx, cache)
	if err != nil || serial != checked.seal.CacheSerial {
		return "", fmt.Errorf("WINCACHE NTFS identity changed before write mount: %v", err)
	}
	result = withCacheMount(ctx, cache, true, func(point string) (result error) {
		files, err := openFactoryFiles(point, true)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, files.close()) }()
		for index, item := range imageNames {
			if !sameNTFSSnapshot(checked.files[index], files.stats[index]) {
				return fmt.Errorf("%s changed across the isolated mount boundary", item)
			}
		}
		if err := matchImmutableFiles(files, point, refs, checked.seal); err != nil {
			return err
		}
		if _, err := readFactoryChain(ctx, files.chainSources(), &checked.seal, true); err != nil {
			return err
		}
		if err := files.stable(); err != nil {
			return err
		}
		flush := func() error { return syncFactoryDir(files.boot) }
		recovery, err = replaceActive(ctx, files.boot, files.stats[1], files.files[2], files.stats[2].Size(), host.registered.blank, flush)
		return err
	})
	if result != nil {
		return recovery, result
	}
	after, err := host.checkOuter(ctx, state, outerQuickLogBytes)
	if err != nil || after != flags {
		return recovery, fmt.Errorf("unmounted WINCACHE offline or flag readback differed; recovery %s: %v", recovery, err)
	}
	return recovery, nil
}

func require0080Provenance(ctx context.Context) error {
	tools := []struct{ path, argument, banner string }{
		{"/usr/bin/ntfs-3g", "--version", "ntfs-3g 2022.10.3"},
		{"/usr/bin/ntfs-3g.probe", "--help", "ntfs-3g.probe 2022.10.3 - Probe NTFS volume mountability"},
		{"/usr/bin/ntfsinfo", "--version", "ntfsinfo v2022.10.3 (libntfs-3g) - Display information about an NTFS Volume."},
		{"/usr/bin/ntfscat", "--version", "ntfscat v2022.10.3 (libntfs-3g) - Concatenate files and print on the standard output."},
	}
	for _, tool := range tools {
		if err := readNTFSVersion(ctx, tool.path, tool.argument, tool.banner); err != nil {
			return err
		}
	}
	return readBookwormNTFSLSVersion(ctx)
}

func withCacheMount(ctx context.Context, cache blockPartition, write bool, use func(string) error) (result error) {
	if err := requireIdleCache(cache); err != nil {
		return err
	}
	point, err := os.MkdirTemp("/run", "cloudos-factory-cache-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.Remove(point)) }()
	mode := "ro"
	if write {
		mode = "rw"
	}
	options := mode + ",no_detach,norecover,noatime,nosuid,nodev,noexec,uid=0,gid=0,umask=0077,permissions,windows_names,posix_nlink"
	driver := systemCommand(context.Background(), "/usr/bin/ntfs-3g", "-o", options, cache.path, point)
	diagnostics := &boundedOutput{limit: 8192}
	driver.Stdout, driver.Stderr = diagnostics, diagnostics
	if err := driver.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- driver.Wait() }()
	var driverExited bool
	defer func() {
		var unmountErr error
		for attempt := 0; attempt < 50; attempt++ {
			unmountErr = syscall.Unmount(point, 0)
			if !errors.Is(unmountErr, syscall.EBUSY) {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
		if unmountErr != nil && !errors.Is(unmountErr, syscall.EINVAL) {
			result = errors.Join(result, fmt.Errorf("WINCACHE unmount failed (no boot handoff): %w", unmountErr))
		}
		if !driverExited {
			select {
			case err := <-done:
				result = errors.Join(result, err)
			case <-time.After(6 * time.Second):
				_ = driver.Process.Kill()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
				}
				result = errors.Join(result, errors.New("ntfs-3g did not confirm clean shutdown"))
				return
			}
		}
		if diagnostics.overflow {
			result = errors.Join(result, errors.New("ntfs-3g diagnostics exceeded bound"))
		} else {
			result = errors.Join(result, checkDriverLogs(diagnostics.String(), cache.path, mode, options))
		}
		if err := requireIdleCache(cache); err != nil {
			result = errors.Join(result, fmt.Errorf("WINCACHE detach readback: %w", err))
		}
	}()
	for attempt := 0; attempt < 120; attempt++ {
		mounts, err := readMounts(mountInfoPath)
		if err != nil {
			return err
		}
		for _, mount := range mounts {
			if mount.target != point {
				continue
			}
			if mount.source != cache.path || mount.kind != "fuseblk" || mount.root != "/" || !mount.hasOptions(mode, "nosuid", "nodev", "noexec", "noatime") {
				return errors.New("ntfs-3g did not mount the exact WINCACHE device with the requested mode and safeguards")
			}
			return use(point)
		}
		select {
		case err := <-done:
			driverExited = true
			return fmt.Errorf("ntfs-3g exited before mounting WINCACHE: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return errors.New("timed out waiting for the verified WINCACHE mount")
}

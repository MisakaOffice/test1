package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	sealDir               = "cloudos-factory-native"
	sealName              = "seal.json"
	maxSecurityDescriptor = 64 << 10
)

func openSealDir(disk diskTarget, create bool) (*os.Root, error) {
	if !disk.installed {
		return nil, errors.New("sealing and sealed handoff require the installed CloudOS P3 root")
	}
	parent, err := openTrustedDir("/var/lib")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	var stat syscall.Stat_t
	var fs syscall.Statfs_t
	if err := errors.Join(syscall.Fstat(int(parent.Fd()), &stat), syscall.Fstatfs(int(parent.Fd()), &fs)); err != nil || fs.Type != 0xef53 || linuxDevice(uint64(stat.Dev)) != disk.parts[2].dev {
		return nil, fmt.Errorf("factory seal storage is not on enrolled ext4 P3: %v", err)
	}
	if create {
		if err := syscall.Mkdirat(int(parent.Fd()), sealDir, 0700); err == nil {
			if err := parent.Sync(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	fd, err := syscall.Openat(int(parent.Fd()), sealDir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), sealDir)
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || !rootOwned(info, true) || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Dev != stat.Dev {
		return nil, fmt.Errorf("seal directory must be root-only on enrolled P3: %v", err)
	}
	return os.OpenRoot(fmt.Sprintf("/proc/thread-self/fd/%d", fd))
}

func readSeal(root *os.Root) (sealRecord, string, error) {
	file, err := root.OpenFile(sealName, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return sealRecord{}, "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !rootOwned(info, false) || info.Mode().Perm() != 0600 || info.Size() < 2 || info.Size() > maxSealBytes {
		return sealRecord{}, "", fmt.Errorf("seal must be a bounded, single-link root-owned 0600 file: %v", err)
	}
	data, err := fileBound(file, maxSealBytes)
	if err != nil {
		return sealRecord{}, "", err
	}
	if err := requireSnapshot(root, sealName, info); err != nil {
		return sealRecord{}, "", err
	}
	return decodeSeal(data)
}

func publishSeal(root *os.Root, record sealRecord) (string, error) {
	data, generation, err := encodeSeal(record)
	if err != nil {
		return "", err
	}
	if _, _, err := decodeSeal(data); err != nil {
		return "", err
	}
	id, err := vhdx.NewGUID()
	if err != nil {
		return "", err
	}
	name := ".seal-" + id.String()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(name)
	if err := errors.Join(file.Chmod(0600), writeAll(file, data), file.Sync(), file.Close()); err != nil {
		return "", err
	}
	if err := root.Rename(name, sealName); err != nil {
		return "", err
	}
	if err := syncFactoryDir(root); err != nil {
		return "", err
	}
	actual, actualGeneration, err := readSeal(root)
	if err != nil || actualGeneration != generation || actual != record {
		return "", fmt.Errorf("cannot confirm published seal: %v", err)
	}
	return generation, nil
}

func syncFactoryDir(root *os.Root) error {
	file, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func revokeSeal(root *os.Root) error {
	if err := root.Remove(sealName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncFactoryDir(root)
}

func (host linuxHost) loadSeal(state identity) (sealRecord, string, error) {
	root, err := openSealDir(state.disk, false)
	if err != nil {
		return sealRecord{}, "", fmt.Errorf("cannot open seal storage; run the root-only seal command: %w", err)
	}
	defer root.Close()
	record, generation, err := readSeal(root)
	if err != nil {
		return sealRecord{}, "", fmt.Errorf("cannot read factory seal; run the root-only seal command: %w", err)
	}
	return record, generation, record.checkDeployment(host.registered, state.disk)
}

func (host linuxHost) statusSeal(state identity) error {
	_, _, err := host.loadSeal(state)
	if err != nil {
		return maintenanceError(err)
	}
	return nil
}

func (host linuxHost) sealCache(ctx context.Context, state identity) (string, error) {
	if !state.disk.installed {
		return "", errors.New("seal must be run offline from the installed P3 CloudOS system")
	}
	root, err := openSealDir(state.disk, true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := revokeSeal(root); err != nil {
		return "", fmt.Errorf("invalidate previous seal before maintenance: %w", err)
	}
	return host.buildSeal(ctx, root, state, nil)
}

func (host linuxHost) buildSeal(ctx context.Context, root *os.Root, state identity, catalog *baseline.Catalog) (string, error) {
	cache := state.disk.parts[3]
	if _, err := host.checkOuter(ctx, state, logMaxBytes); err != nil {
		return "", err
	}
	record := newSeal(host.registered, state.disk)
	serial, refs, err := readCacheIdentity(ctx, cache)
	if err != nil {
		return "", err
	}
	record.CacheSerial = serial
	var activeRef ntfsReference
	if catalog != nil {
		if catalog.Active == nil {
			return "", errors.New("missing registered active Windows layer")
		}
		activeRef, err = readVersionReference(ctx, cache, activeName)
		if err != nil || versionFileID(activeRef) != catalog.Active.FileID {
			return "", errors.Join(errors.New("active Windows layer differs from the registered NTFS identity"), err)
		}
	}
	err = withCacheMount(ctx, cache, false, func(point string) (result error) {
		files, err := openFactoryFiles(point, true)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, files.close()) }()
		immutable, err := immutableFiles(files, point, refs)
		if err != nil {
			return err
		}
		sources := files.chainSources()
		if err := authenticateBaseline(ctx, host.registered, sources); err != nil {
			return err
		}
		var chain factoryChain
		if catalog == nil {
			chain, err = readFactoryChain(ctx, sources, nil, true)
		} else {
			if files.stats[1].Sys().(*syscall.Stat_t).Ino != activeRef.Number {
				return errors.New("mounted active Windows layer differs from offline NTFS identity")
			}
			path, errPath := versionAncestry(*catalog, catalog.Active.Parent)
			if errPath != nil {
				return errPath
			}
			mount := versionMount{point, files.boot}
			var parents []versionSource
			for _, version := range path[1:] {
				name := version.ID.ImageName()
				object, err := mount.open(name)
				if err != nil {
					return err
				}
				defer func() { result = errors.Join(result, object.stable(mount), object.file.Close()) }()
				if err := verifyDigest(ctx, object.file, object.info.Size(), version.Image.ContentDigest); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				parents = append(parents, object.source(name))
			}
			chain, err = readAdoptedSealChain(ctx, sources, parents)
		}
		if err != nil {
			return err
		}
		if record.Inner, err = host.checkInner(ctx, chain, nil); err != nil {
			return err
		}
		for index, hash := range [2][32]byte{host.registered.base, host.registered.blank} {
			image := chain.images[index*2]
			image.File, image.SHA256 = immutable[index], hash
			record.Images[index] = image
		}
		return errors.Join(files.stable(), matchImmutableFiles(files, point, refs, record))
	})
	if err != nil {
		return "", err
	}
	if err := host.recheck(ctx, state); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return publishSeal(root, record)
}

func readCacheIdentity(ctx context.Context, cache blockPartition) (serial uint64, refs [2]ntfsReference, err error) {
	if err := requireIdleCache(cache); err != nil {
		return 0, refs, err
	}
	file, err := openBlock(cache.path, cache.dev, syscall.O_EXCL)
	if err != nil {
		return 0, refs, err
	}
	var boot [512]byte
	if err := errors.Join(readAt(file, boot[:], 0), file.Close()); err != nil {
		return 0, refs, err
	}
	serial = le.Uint64(boot[72:])
	if string(boot[3:11]) != "NTFS    " || le.Uint16(boot[510:]) != 0xaa55 || serial == 0 {
		return 0, refs, errors.New("cannot identify exact WINCACHE NTFS volume")
	}
	for index, name := range [2]string{baseName, blankName} {
		info, err := runTool(ctx, "/usr/bin/ntfsinfo", 128<<10, "-t", "-F", factoryCachePath+"/"+name, cache.path)
		if err != nil {
			return 0, refs, err
		}
		refs[index], err = parseNTFSReference(info)
		if err != nil {
			return 0, refs, fmt.Errorf("%s: %w", name, err)
		}
	}
	return serial, refs, nil
}

func factoryDirectoryProtection(point string) ([32]byte, error) {
	return factoryDirectoryDigest(point, instanceDirectoryDescriptor(), versionDescriptor)
}

func protectionDescriptors(point string) ([2][32]byte, error) {
	var protection [2][32]byte
	directories, err := factoryDirectoryProtection(point)
	if err != nil {
		return protection, err
	}
	for index, name := range []string{baseName, blankName} {
		descriptor, err := versionDescriptor(point + factoryCachePath + "/" + name)
		if err != nil {
			return protection, fmt.Errorf("WINCACHE%s/%s: %w", factoryCachePath, name, err)
		}
		protection[index] = factoryFileProtection(directories, descriptor)
	}
	return protection, nil
}

func immutableFiles(files *cacheFiles, point string, refs [2]ntfsReference) ([2]sealedFile, error) {
	var result [2]sealedFile
	protection, err := protectionDescriptors(point)
	if err != nil {
		return result, err
	}
	for index, fileIndex := range [2]int{0, 2} {
		info := files.stats[fileIndex]
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Ino != refs[index].Number || stat.Nlink != 1 {
			return result, fmt.Errorf("%s does not match offline NTFS file reference %s", imageNames[fileIndex], strconv.FormatUint(refs[index].Number, 10))
		}
		result[index] = sealedFile{stat.Ino, refs[index].Sequence, info.Size(), info.ModTime().UnixNano(), stat.Ctim.Nano(), protection[index]}
	}
	return result, nil
}

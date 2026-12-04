package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"syscall"
)

func readVersionReference(ctx context.Context, cache blockPartition, name string) (ntfsReference, error) {
	if !mutableProtectionTarget(name) && !generatedWorkingFile.MatchString(name) && name != baseName && name != blankName && name != activeName {
		return ntfsReference{}, errors.New("unregistered version filename")
	}
	if err := requireIdleCache(cache); err != nil {
		return ntfsReference{}, err
	}
	info, err := runTool(ctx, "/usr/bin/ntfsinfo", 128<<10, "-t", "-F", "/CloudOS/Boot/"+name, cache.path)
	if err != nil {
		return ntfsReference{}, err
	}
	return parseNTFSReference(info)
}

func versionDescriptor(path string) ([]byte, error) {
	buffer := make([]byte, maxSecurityDescriptor)
	count, err := syscall.Getxattr(path, "system.ntfs_acl", buffer)
	if err != nil || count < 1 || count > len(buffer) {
		return nil, fmt.Errorf("cannot read version access descriptor: %v", err)
	}
	return buffer[:count], checkWindowsReadOnly(buffer[:count])
}

func versionFileEvidence(point, name string, protect bool) (versionProof, error) {
	if !mutableProtectionTarget(name) && (protect || name != baseName && name != blankName) {
		return versionProof{}, errors.New("not a permitted immutable baseline file")
	}
	digest := sha256.New()
	for _, directory := range []string{"", "/CloudOS", "/CloudOS/Boot"} {
		if err := noAlternateType(point+directory, ".", true); err != nil {
			return versionProof{}, err
		}
		sd, err := versionDescriptor(point + directory)
		if err != nil {
			return versionProof{}, err
		}
		part := sumBytes(sd)
		digest.Write(part[:])
	}
	boot := point + "/CloudOS/Boot"
	root, err := os.OpenRoot(boot)
	if err != nil {
		return versionProof{}, err
	}
	defer root.Close()
	if err := noAlternateType(boot, name, false); err != nil {
		return versionProof{}, err
	}
	file, before, err := openRegular(root, name, maxVirtualSize+maxVirtualSize/64)
	if err != nil {
		return versionProof{}, err
	}
	defer file.Close()
	if before.Sys().(*syscall.Stat_t).Nlink != 1 {
		return versionProof{}, errors.New("refusing multi-link version object")
	}
	pinned := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	if protect {
		canonical, err := versionDescriptor(boot + "/" + baseName)
		if err != nil {
			return versionProof{}, err
		}
		if err := syscall.Setxattr(pinned, "system.ntfs_acl", canonical, 0); err != nil {
			return versionProof{}, err
		}
		if err := file.Sync(); err != nil {
			return versionProof{}, err
		}
		if readback, err := versionDescriptor(pinned); err != nil || !bytes.Equal(canonical, readback) {
			return versionProof{}, fmt.Errorf("immutable descriptor readback differs: %v", err)
		}
	}
	sd, err := versionDescriptor(pinned)
	if err != nil {
		return versionProof{}, err
	}
	info, err := file.Stat()
	if err != nil {
		return versionProof{}, err
	}
	visible, err := root.Lstat(name)
	if err != nil || !os.SameFile(before, info) || !sameNTFSSnapshot(info, visible) || before.Size() != info.Size() || !before.ModTime().Equal(info.ModTime()) {
		return versionProof{}, errors.New("immutable version changed during access verification")
	}
	stat := info.Sys().(*syscall.Stat_t)
	part := sumBytes(sd)
	return versionProof{File: sealedFile{Reference: stat.Ino, Size: info.Size(), Modified: info.ModTime().UnixNano(), Changed: stat.Ctim.Nano(), Protection: sumBytes(append(digest.Sum(nil), part[:]...))}}, nil
}

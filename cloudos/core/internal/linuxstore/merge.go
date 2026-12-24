package linuxstore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var ErrAtomicBootMismatch = errors.New("kernel, initrd and root filesystem must switch atomically as a complete verified set")

type MergeInput struct {
	BaseKernelPath   string
	BaseInitrdPath   string
	BaseRootPath     string
	UpperDir         string
	StagedKernelPath string
	StagedInitrdPath string
	OutKernelPath    string
	OutInitrdPath    string
	OutRootPath      string
}

type RootMerger interface {
	Merge(ctx context.Context, in MergeInput) error
}

func DefaultMerger() RootMerger {
	return defaultPlatformMerger()
}

func resolveAtomicBootPair(ctx context.Context, in MergeInput) error {
	stagedKernel := in.StagedKernelPath
	stagedInitrd := in.StagedInitrdPath
	if stagedKernel == "" {
		candidate := filepath.Join(in.UpperDir, ".cloudos-boot-update", "kernel")
		if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() {
			stagedKernel = candidate
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if stagedInitrd == "" {
		candidate := filepath.Join(in.UpperDir, ".cloudos-boot-update", "initrd")
		if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() {
			stagedInitrd = candidate
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if (stagedKernel == "") != (stagedInitrd == "") {
		return ErrAtomicBootMismatch
	}
	// If the guest touched /boot/vmlinuz* or /boot/initrd* inside upper without providing an atomic boot pair, refuse silent mismatch.
	bootUpper := filepath.Join(in.UpperDir, "boot")
	if entries, err := os.ReadDir(bootUpper); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "vmlinuz") || strings.HasPrefix(name, "initrd") || strings.HasPrefix(name, "initramfs") {
				if stagedKernel == "" || stagedInitrd == "" {
					return fmt.Errorf("%w: /boot/%s modified without atomic kernel+initrd bundle", ErrAtomicBootMismatch, name)
				}
			}
		}
	}
	srcKernel, srcInitrd := in.BaseKernelPath, in.BaseInitrdPath
	if stagedKernel != "" {
		srcKernel, srcInitrd = stagedKernel, stagedInitrd
	}
	if err := copyVerifiedRegularFile(ctx, srcKernel, in.OutKernelPath); err != nil {
		return fmt.Errorf("stage kernel: %w", err)
	}
	if err := copyVerifiedRegularFile(ctx, srcInitrd, in.OutInitrdPath); err != nil {
		return fmt.Errorf("stage initrd: %w", err)
	}
	return nil
}

func copyVerifiedRegularFile(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return fmt.Errorf("expected non-empty regular file: %s", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	srcHash := sha256.New()
	sparseOut := &sparse{file: out}
	written, copyErr := io.Copy(io.MultiWriter(sparseOut, srcHash), io.LimitReader(in, info.Size()+1))
	if copyErr == nil && written != info.Size() {
		copyErr = errors.New("source size changed during copy")
	}
	if copyErr == nil {
		copyErr = out.Truncate(sparseOut.size)
	}
	if copyErr == nil {
		copyErr = out.Sync()
	}
	if copyErr != nil {
		out.Close()
		_ = os.Remove(dst)
		return copyErr
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		out.Close()
		return err
	}
	dstHash := sha256.New()
	if _, err := io.Copy(dstHash, out); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if !bytes.Equal(srcHash.Sum(nil), dstHash.Sum(nil)) {
		return errors.New("staged file read-back digest mismatch")
	}
	return ctx.Err()
}

// OverlayTreeApply applies an OverlayFS upper directory onto a mounted or unpacked target directory,
// preserving deletions (char 0,0 whiteouts and .wh.<name>), opaque directory replacements,
// permissions (including setuid/setgid/sticky), symlinks, hardlinks, ownership, and xattrs/capabilities.
func OverlayTreeApply(targetRoot, upperRoot string) error {
	seenHardlinks := map[uint64]string{}
	return applyOverlayDir(targetRoot, upperRoot, "", seenHardlinks)
}

func applyOverlayDir(targetRoot, upperRoot, relDir string, seenHardlinks map[uint64]string) error {
	srcDir := filepath.Join(upperRoot, relDir)
	dstDir := filepath.Join(targetRoot, relDir)
	srcInfo, err := os.Lstat(srcDir)
	if err != nil {
		return err
	}
	if !srcInfo.IsDir() {
		return fmt.Errorf("expected directory at %s", srcDir)
	}
	opaque, err := isOpaqueDir(srcDir, srcInfo)
	if err != nil {
		return err
	}
	if relDir != "" {
		if existing, statErr := os.Lstat(dstDir); statErr == nil {
			if !existing.IsDir() || opaque {
				if err := os.RemoveAll(dstDir); err != nil {
					return err
				}
				if err := os.MkdirAll(dstDir, srcInfo.Mode().Perm()); err != nil {
					return err
				}
			}
		} else if errors.Is(statErr, os.ErrNotExist) {
			if err := os.MkdirAll(dstDir, srcInfo.Mode().Perm()); err != nil {
				return err
			}
		} else {
			return statErr
		}
	} else if opaque {
		existingEntries, err := os.ReadDir(dstDir)
		if err != nil {
			return err
		}
		for _, item := range existingEntries {
			if err := os.RemoveAll(filepath.Join(dstDir, item.Name())); err != nil {
				return err
			}
		}
	}

	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	// First pass: process whiteouts so deletions happen before recreations.
	for _, entry := range entries {
		name := entry.Name()
		if name == ".wh..wh..opq" || name == ".cloudos-boot-update" || strings.HasSuffix(name, ".cloudos-xattr") {
			continue
		}
		if whTarget, ok := strings.CutPrefix(name, ".wh."); ok && whTarget != "" {
			if err := os.RemoveAll(filepath.Join(dstDir, whTarget)); err != nil {
				return err
			}
			continue
		}
		fullSrc := filepath.Join(srcDir, name)
		info, err := os.Lstat(fullSrc)
		if err != nil {
			return err
		}
		if isOverlayWhiteout(info) {
			if err := os.RemoveAll(filepath.Join(dstDir, name)); err != nil {
				return err
			}
		}
	}

	// Second pass: apply additions and updates.
	for _, entry := range entries {
		name := entry.Name()
		if name == ".wh..wh..opq" || name == ".cloudos-boot-update" || strings.HasPrefix(name, ".wh.") || strings.HasSuffix(name, ".cloudos-xattr") {
			continue
		}
		fullSrc := filepath.Join(srcDir, name)
		info, err := os.Lstat(fullSrc)
		if err != nil {
			return err
		}
		if isOverlayWhiteout(info) {
			continue
		}
		childRel := filepath.Join(relDir, name)
		fullDst := filepath.Join(targetRoot, childRel)

		if info.IsDir() {
			if err := applyOverlayDir(targetRoot, upperRoot, childRel, seenHardlinks); err != nil {
				return err
			}
			continue
		}

		if err := os.RemoveAll(fullDst); err != nil {
			return err
		}

		if key, ok := hardlinkKey(info); ok {
			if firstDst, exists := seenHardlinks[key]; exists {
				if err := os.Link(firstDst, fullDst); err != nil {
					return err
				}
				continue
			}
			seenHardlinks[key] = fullDst
		}

		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			linkTarget, err := os.Readlink(fullSrc)
			if err != nil {
				return err
			}
			if err := os.Symlink(linkTarget, fullDst); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := copyOverlayFile(fullSrc, fullDst, info); err != nil {
				return err
			}
		default:
			if err := copySpecialNode(fullSrc, fullDst, info); err != nil {
				return err
			}
		}
		if err := copyOwnership(info, fullDst); err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if err := os.Chmod(fullDst, info.Mode()); err != nil {
				return err
			}
		}
		if err := copyXattrs(fullSrc, fullDst); err != nil {
			return err
		}
	}

	if relDir != "" {
		if err := copyOwnership(srcInfo, dstDir); err != nil {
			return err
		}
		if err := os.Chmod(dstDir, srcInfo.Mode()); err != nil {
			return err
		}
		if err := copyXattrs(srcDir, dstDir); err != nil {
			return err
		}
	}
	return nil
}

func copyOverlayFile(src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

// TarRootMerger provides a deterministic tar-backed root image merger for unit and cross-platform tests
// where loop-mounting ext4 requires Linux root privileges. On Linux production hosts, LoopExt4Merger is used.
type TarRootMerger struct{}

func PackTarRootTree(srcDir, outPath string) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.Walk(srcDir, func(current string, info fs.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, current)
		if err != nil || rel == "." {
			return err
		}
		if strings.HasSuffix(rel, ".cloudos-xattr") {
			return nil
		}
		slash := filepath.ToSlash(rel)
		var link string
		if info.Mode()&fs.ModeSymlink != 0 {
			link, err = os.Readlink(current)
			if err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = slash
		hdr.PAXRecords, err = readPortableXattrs(current)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(current)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, f)
			closeErr := f.Close()
			if err := errors.Join(copyErr, closeErr); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return os.WriteFile(outPath, buf.Bytes(), 0600)
}

func UnpackTarRootTree(tarPath, dstDir string) error {
	raw, err := os.ReadFile(tarPath)
	if err != nil {
		return err
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		clean := filepath.Clean(filepath.FromSlash(hdr.Name))
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return errors.New("unsafe path in tar root fixture")
		}
		target := filepath.Join(dstDir, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, fs.FileMode(hdr.Mode)); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, tr)
			closeErr := f.Close()
			if err := errors.Join(copyErr, closeErr); err != nil {
				return err
			}
			_ = os.Chmod(target, fs.FileMode(hdr.Mode))
		}
		if len(hdr.PAXRecords) > 0 {
			if err := writePortableXattrs(target, hdr.PAXRecords); err != nil {
				return err
			}
		}
	}
}

func (TarRootMerger) Merge(ctx context.Context, in MergeInput) error {
	if err := resolveAtomicBootPair(ctx, in); err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(in.OutRootPath), ".tarmerge-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	if err := UnpackTarRootTree(in.BaseRootPath, work); err != nil {
		return err
	}
	if err := OverlayTreeApply(work, in.UpperDir); err != nil {
		return err
	}
	return PackTarRootTree(work, in.OutRootPath)
}

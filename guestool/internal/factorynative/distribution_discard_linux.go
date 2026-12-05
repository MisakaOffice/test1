package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"clouddesktop/guestool/internal/imagebundle"
)

const distributionJournal = "chunks.state"

func DiscardDistribution(ctx context.Context, manifest imagebundle.Manifest, token string) error {
	if err := validateDistributionManifest(manifest); err != nil {
		return err
	}
	_, err := withDistributionTarget(ctx, func(target distributionTarget) (bool, error) {
		preview := previewDistribution(target.status(), manifest)
		if err := checkDistributionConsent(preview, token); err != nil {
			return false, err
		}
		if preview.Action == "synced" {
			return false, errors.New("refusing to discard a committed release")
		}
		clean := func(point string) error {
			err := withDistributionScratch(point, manifest, false, func(root *os.Root, path string) error {
				return discardDistributionFiles(ctx, root, manifest, preview.State.Empty, func(name string) error { return checkNTFSObjectType(path, name, false, false) })
			})
			return err
		}
		if target.blank != nil {
			return true, target.blank.mount(ctx, true, clean)
		}
		return true, target.session.store.mount(ctx, true, true, func(mount versionMount) error { return clean(mount.point) })
	})
	return err
}

func discardDistributionFiles(ctx context.Context, root *os.Root, manifest imagebundle.Manifest, empty bool, verifyType func(string) error) error {
	allowed := map[string]int64{distributionJournal: 16 * mib}
	if empty {
		allowed[imagebundle.V0Filename] = manifest.V0.Size
	}
	if manifest.V1 != nil {
		allowed[imagebundle.V1Filename] = manifest.V1.Size
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	names, err := directory.Readdirnames(len(allowed) + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return errors.Join(err, directory.Close())
	}
	if err := directory.Close(); err != nil {
		return err
	}
	proofs := make(map[string]os.FileInfo, len(names))
	for _, name := range names {
		limit, ok := allowed[name]
		if !ok {
			return fmt.Errorf("unrecognized receive staging entry %q", name)
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || info.Size() > limit {
			return fmt.Errorf("refusing unrecognized receive staging file %q", name)
		}
		if err := verifyType(name); err != nil {
			return err
		}
		proofs[name] = info
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, name := range []string{imagebundle.V0Filename, imagebundle.V1Filename, distributionJournal} {
		if info, ok := proofs[name]; ok {
			if err := requireSnapshot(root, name, info); err != nil {
				return err
			}
			if err := root.Remove(name); err != nil {
				return err
			}
		}
	}
	return syncFactoryDir(root)
}

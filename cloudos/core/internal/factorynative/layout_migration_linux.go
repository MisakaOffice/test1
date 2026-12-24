package factorynative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/linuximage"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func checkMigrationFile(ctx context.Context, name string, image sealedImage, actual sealedFile, before int64, reader io.ReaderAt) error {
	expected := image.File
	if expected.Reference != actual.Reference || expected.Size != actual.Size || expected.Modified != actual.Modified || expected.Protection != actual.Protection || actual.Changed != before {
		return fmt.Errorf("%s: seal metadata or ACL changed during migration", name)
	}
	if name == blankName && actual.Size <= maxTemplate {
		return verifyDigest(ctx, reader, actual.Size, image.SHA256)
	}
	if expected.Changed != actual.Changed {
		return fmt.Errorf("%s: unexpected sealed change time", name)
	}
	return nil
}

func verifyMigratedFiles(ctx context.Context, point string, record sealRecord, rows []linuxstore.Row, blankBefore os.FileInfo) error {
	files, err := openFactoryFiles(point, true)
	if err != nil {
		return err
	}
	defer files.close()
	for index, name := range []string{baseName, blankName} {
		proof, err := versionFileEvidence(point, name, false)
		if err != nil {
			return err
		}
		before := record.Images[index].File.Changed
		if name == blankName {
			if !os.SameFile(blankBefore, files.stats[2]) || !sameNTFSSnapshot(blankBefore, files.stats[2]) {
				return errors.New("template changed during directory move")
			}
			before = blankBefore.Sys().(*syscall.Stat_t).Ctim.Nano()
		}
		if err := checkMigrationFile(ctx, name, record.Images[index], proof.File, before, files.files[index*2]); err != nil {
			return err
		}
	}
	pool, err := openManagedCacheDirectory(point, cachelayout.Systems, false)
	if err != nil || pool == nil {
		return errors.Join(errors.New("missing protected Systems directory"), err)
	}
	defer pool.Close()
	if _, err := checkManagedCacheDirectory(point, cachelayout.UserData, false); err != nil {
		return err
	}
	for _, row := range rows {
		if row.CachePARTUUID == "" {
			continue
		}
		for _, member := range row.Members {
			if member.Kind != "root.ext4" {
				continue
			}
			file, err := linuxstore.OpenCacheImage(pool, row.InstanceID, strings.ToLower(member.Slot))
			if err != nil {
				return err
			}
			info, err := file.Stat()
			if err := errors.Join(err, file.Close()); err != nil || info.Size() != member.Size {
				return errors.Join(errors.New("Linux slot size mismatch"), err)
			}
		}
	}
	return files.stable()
}

func MigrateOfflineCache(ctx context.Context, p3, cache, esp, helpers string) error {
	mounts, err := readMounts(mountInfoPath)
	if err != nil {
		return err
	}
	if p3 == cache || p3 == esp || cache == esp {
		return errors.New("offline partitions must use distinct mount points")
	}
	for point, kind := range map[string]string{p3: "ext4", cache: "fuseblk", esp: "vfat"} {
		found := false
		for _, mount := range mounts {
			if mount.target == point && mount.root == "/" && mount.kind == kind && mount.hasOptions("rw", "nosuid", "nodev") {
				found = true
			}
		}
		if !found || point == "/" {
			return fmt.Errorf("expected offline %s mount at %s", kind, point)
		}
	}
	profileData, err := os.ReadFile(filepath.Join(p3, profilePath))
	if err != nil {
		return err
	}
	registered, err := parseProfile(profileData)
	if err != nil {
		return err
	}
	state, err := os.OpenRoot(filepath.Join(p3, "var/lib", sealDir))
	if err != nil {
		return err
	}
	defer state.Close()
	record, _, err := readSeal(state)
	if err != nil || record.Disk != registered.disk.String() || record.Partitions[0].ID != registered.esp.String() || record.Partitions[3].ID != registered.cache.String() || record.SystemID != registered.systemID {
		return errors.Join(errors.New("factory seal and enrollment disagree"), err)
	}
	volume, err := os.OpenRoot(esp)
	if err != nil {
		return err
	}
	defer volume.Close()
	boot, err := espDirectory(volume, false, "EFI", "Microsoft", "Boot")
	if err != nil {
		return err
	}
	defer boot.Close()
	oldBCD, err := readESPFile(boot, "BCD")
	if err != nil {
		return err
	}
	next, err := MigrateFactoryBCD(oldBCD, registered.disk.String(), registered.cache.String())
	if err != nil {
		return err
	}
	identity, err := bcdTemplateIdentity(next)
	if err != nil || identity.esp != registered.esp {
		return errors.Join(errors.New("factory BCD references another ESP"), err)
	}
	linux, err := os.OpenRoot(filepath.Join(p3, "cloudos-linux"))
	if err != nil {
		return err
	}
	defer linux.Close()
	rows, err := linuxstore.List(linux)
	if err != nil {
		return err
	}
	var ids []string
	for _, row := range rows {
		if row.CachePARTUUID == "" {
			continue
		}
		if !strings.EqualFold(row.CachePARTUUID, registered.cache.String()) || !strings.EqualFold(row.PoolPARTUUID, record.Partitions[2].ID) || row.HasPendingTx || row.Draft != nil {
			return fmt.Errorf("unexpected or busy Linux instance %s", row.InstanceID)
		}
		ids = append(ids, row.InstanceID)
	}
	root, err := os.OpenRoot(cache)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := EnsureLinuxCacheDirectory(cache); err != nil {
		return err
	}
	blankBefore, err := root.Lstat("CloudOS/Boot/" + blankName)
	if err != nil || !blankBefore.Mode().IsRegular() {
		return errors.Join(errors.New("missing legacy factory template"), err)
	}
	prepareTransfer := func() error {
		cloud, err := factoryDir(root, "CloudOS")
		if err != nil {
			return err
		}
		defer cloud.Close()
		transfer, err := distributionChild(cloud, filepath.Base(cachelayout.Transfer), true, checkDistributionDirectory)
		if err != nil {
			return err
		}
		return transfer.Close()
	}
	return cachelayout.Migrate(root, ids, prepareTransfer, func() error {
		if err := verifyMigratedFiles(ctx, cache, record, rows, blankBefore); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := linuxstore.UpgradeLayoutInitrd(ctx, p3, id, filepath.Join(helpers, filepath.Base(linuximage.DefaultRootHelperPath)), filepath.Join(helpers, filepath.Base(linuximage.DefaultShutdownHelperPath))); err != nil {
				return err
			}
		}
		if err := publishESPAsset(ctx, boot, boot, "BCD.layout-new", next); err != nil {
			return err
		}
		if err := renameESPNoReplace(boot, boot, "BCD", "BCD.layout-backup"); err != nil {
			return err
		}
		if err := renameESPNoReplace(boot, boot, "BCD.layout-new", "BCD"); err != nil {
			return errors.Join(err, renameESPNoReplace(boot, boot, "BCD.layout-backup", "BCD"))
		}
		got, err := readESPFile(boot, "BCD")
		if err := errors.Join(err, syncESPDirectory(boot)); err != nil || !bytes.Equal(got, next) {
			return errors.Join(errors.New("BCD readback failed; discard staging disk"), err)
		}
		return nil
	})
}

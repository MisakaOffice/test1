//go:build linux || windows

package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

const espManager = "bootmgfw.efi"

func ensureFactoryLoader(ctx context.Context, dir *os.Root, digest string, source func() ([]byte, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const name = "factory.efi"
	data, err := readInstanceESPFile(dir, name)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh {
		data, err = source()
	}
	if err != nil {
		return fmt.Errorf("read factory EFI: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return errors.New("factory EFI digest mismatch; not replacing the boot loader")
	}
	if err := checkEFIApplication(data, factoryLoader); err != nil {
		return err
	}
	if fresh {
		return publishESPAsset(ctx, dir, dir, name, data)
	}
	return nil
}

func checkInstanceESPRecord(target InstanceBCDTarget, instance systemcatalog.Instance) error {
	if _, _, err := target.binding(); err != nil {
		return err
	}
	if instance.InstanceID != target.InstanceID || instance.OSType != "windows" {
		return errors.New("ESP target is not the selected Windows instance")
	}
	count := 0
	for _, artifact := range instance.Artifacts {
		if artifact.Role == systemcatalog.RoleBootConfig {
			if artifact.Name != "instance.bcd" {
				return errors.New("unexpected instance BCD name")
			}
			count++
		}
	}
	if count != 1 {
		return errors.New("expected exactly one registered instance BCD")
	}
	return nil
}

func espDirectory(root *os.Root, create bool, components ...string) (*os.Root, error) {
	parent := root
	for _, name := range components {
		child, err := openESPDirectory(parent, name, create)
		if parent != root {
			parent.Close()
		}
		if err != nil {
			return nil, err
		}
		parent = child
	}
	return parent, nil
}

func openESPDirectory(parent *os.Root, name string, create bool) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := parent.Mkdir(name, 0700); err != nil {
			return nil, err
		}
		if err := syncESPDirectory(parent); err != nil {
			return nil, err
		}
		before, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeType != os.ModeDir {
		return nil, fmt.Errorf("unexpected ESP directory %s", name)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.Join(fmt.Errorf("ESP directory changed: %s", name), err, child.Close())
	}
	return child, nil
}

func readInstanceESPFile(root *os.Root, name string) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > instanceBCDMax {
		return nil, fmt.Errorf("invalid ESP file %s", name)
	}
	file, err := root.OpenFile(name, os.O_RDONLY|espReadFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !sameSnapshot(before, info) || !singleESPLink(file, info) {
		return nil, fmt.Errorf("linked or changed ESP file %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, before.Size()+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != before.Size() {
		return nil, fmt.Errorf("ESP file size changed: %s", name)
	}
	return data, requireSnapshot(root, name, before)
}

func factoryESPManager(efi *os.Root) ([]byte, error) {
	boot, err := espDirectory(efi, false, "Microsoft", "Boot")
	if err != nil {
		return nil, err
	}
	defer boot.Close()
	data, err := readInstanceESPFile(boot, espManager)
	if err != nil {
		return nil, err
	}
	return data, checkMicrosoftEFI(data)
}

func deployInstanceESPRoot(ctx context.Context, root *os.Root, target InstanceBCDTarget, instance systemcatalog.Instance, bcd []byte) error {
	return deployInstanceWithManager(ctx, root, target, instance, bcd, factoryESPManager)
}

func deployInstanceWithManager(ctx context.Context, root *os.Root, target InstanceBCDTarget, instance systemcatalog.Instance, bcd []byte, source func(*os.Root) ([]byte, error)) error {
	if err := checkInstanceESPRecord(target, instance); err != nil {
		return err
	}
	if len(bcd) > instanceBCDMax {
		return errors.New("oversize instance BCD")
	}
	if err := verifyRecordedBCD(bcd, target, instance); err != nil {
		return err
	}
	efi, err := openESPDirectory(root, "EFI", false)
	if err != nil {
		return err
	}
	defer efi.Close()
	manager, err := source(efi)
	if err != nil {
		return err
	}
	if err := checkMicrosoftEFI(manager); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pool, err := espDirectory(efi, true, "CloudOS", "Instances", target.PoolID)
	if err != nil {
		return err
	}
	defer pool.Close()
	dir, err := openESPDirectory(pool, target.InstanceID, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := publishInstanceESPFiles(ctx, pool, dir, bcd, manager); err != nil {
		return err
	}
	return verifyInstanceWithManager(root, target, instance, source)
}

func verifyInstanceESPRoot(root *os.Root, target InstanceBCDTarget, instance systemcatalog.Instance) error {
	return verifyInstanceWithManager(root, target, instance, factoryESPManager)
}

func verifyInstanceWithManager(root *os.Root, target InstanceBCDTarget, instance systemcatalog.Instance, source func(*os.Root) ([]byte, error)) error {
	if err := checkInstanceESPRecord(target, instance); err != nil {
		return err
	}
	efi, err := openESPDirectory(root, "EFI", false)
	if err != nil {
		return err
	}
	defer efi.Close()
	manager, err := source(efi)
	if err != nil {
		return err
	}
	dir, err := espDirectory(efi, false, "CloudOS", "Instances", target.PoolID, target.InstanceID)
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := instanceESPNames(dir)
	if err != nil {
		return err
	}
	if len(names) != 2 || !names["BCD"] || !names[espManager] {
		return errors.New("instance ESP directory must contain only BCD and bootmgfw.efi")
	}
	bcd, err := readInstanceESPFile(dir, "BCD")
	if err != nil {
		return err
	}
	installed, err := readInstanceESPFile(dir, espManager)
	if err != nil {
		return err
	}
	return verifyInstanceESPCopies(manager, installed, bcd, target, instance)
}

func instanceESPNames(dir *os.Root) (map[string]bool, error) {
	file, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	names, err := file.Readdirnames(3)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(names) > 2 {
		return nil, errors.New("unexpected extra instance ESP files")
	}
	found := make(map[string]bool, len(names))
	for _, name := range names {
		found[name] = true
	}
	return found, nil
}

func espStageName(dir *os.Root, name string, data []byte) string {
	return fmt.Sprintf(".%s-%s-%x.partial", filepath.Base(dir.Name()), name, sha256.Sum256(data))
}

func publishInstanceESPFiles(ctx context.Context, pool, dir *os.Root, bcd, manager []byte) error {
	names, err := instanceESPNames(dir)
	if err != nil {
		return err
	}
	for name := range names {
		if name != "BCD" && name != espManager {
			return fmt.Errorf("unexpected instance ESP file %s", name)
		}
	}
	if names[espManager] && !names["BCD"] {
		return errors.New("instance manager without BCD; no changes made")
	}
	for _, asset := range []struct {
		name string
		data []byte
	}{{"BCD", bcd}, {espManager, manager}} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if names[asset.name] {
			got, err := readInstanceESPFile(dir, asset.name)
			if err != nil {
				return err
			}
			if !bytes.Equal(got, asset.data) {
				return fmt.Errorf("existing %s differs; not replacing", asset.name)
			}
			continue
		}
		if err := publishESPAsset(ctx, pool, dir, asset.name, asset.data); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func publishESPAsset(ctx context.Context, pool, dir *os.Root, name string, data []byte) error {
	stage := espStageName(dir, name, data)
	before, err := pool.Lstat(stage)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var prefix []byte
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if exists {
		prefix, err = readInstanceESPFile(pool, stage)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(data, prefix) {
			return fmt.Errorf("unexpected content in %s", stage)
		}
		flags = os.O_WRONLY | os.O_APPEND | espReadFlags
	}
	file, err := pool.OpenFile(stage, flags, 0600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !singleESPLink(file, info) || info.Size() != int64(len(prefix)) || exists && !sameSnapshot(before, info) {
		return errors.Join(errors.New("invalid ESP staging file"), err, file.Close())
	}
	if err := errors.Join(writeAll(file, data[len(prefix):]), file.Sync(), file.Close()); err != nil {
		return err
	}
	got, err := readInstanceESPFile(pool, stage)
	if err != nil || !bytes.Equal(got, data) {
		return errors.Join(fmt.Errorf("staging readback failed for %s", name), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := renameESPNoReplace(pool, dir, stage, name); err != nil {
		return err
	}
	if err := errors.Join(syncESPDirectory(dir), syncESPDirectory(pool)); err != nil {
		return err
	}
	got, err = readInstanceESPFile(dir, name)
	if err != nil || !bytes.Equal(got, data) {
		return errors.Join(fmt.Errorf("publication readback failed for %s", name), err)
	}
	return nil
}

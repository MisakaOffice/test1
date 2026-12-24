package factorynative

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

type windowsDeploymentCheck func(string, systemcatalog.Instance, map[systemcatalog.Role]*os.File) (string, error)

func selectWindowsMode(ctx context.Context, catalog systemcatalog.Catalog, id, mode string, verify windowsDeploymentCheck) error {
	if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
		return errors.Join(systemcatalog.ErrBusy, err)
	}
	return catalog.SelectWindowsMode(id, mode, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		if mode == "restore" {
			if err := requireEmptyWindowsLeaf(files[systemcatalog.RoleActive]); err != nil {
				return errors.Join(errors.New("当前工作盘不是空白盘，已保留原模式和数据，未执行还原"), err)
			}
		}
		entry, err := verify(pool, instance, files)
		if err != nil {
			return err
		}
		if !windowsBootEntry.MatchString(entry) {
			return errInstanceBootEntryMissing
		}
		return ctx.Err()
	})
}

func requireEmptyWindowsLeaf(file *os.File) error {
	if file == nil {
		return systemcatalog.ErrOwnership
	}
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	info, err := readEnvelope(file, stat.Size())
	if err != nil {
		return err
	}
	if _, err := loadDiskImage(file, info, &diskImage{}, true); err != nil {
		return errors.Join(errors.New("工作盘有改动或状态不明，请先处理工作层"), err)
	}
	return nil
}

func selectWindowsSlot(ctx context.Context, catalog systemcatalog.Catalog, id, slot string, verify windowsDeploymentCheck) error {
	if slot != "V0" && slot != "V1" {
		return errors.New("默认还原点必须是 V0 或 V1")
	}
	if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
		return errors.Join(systemcatalog.ErrBusy, err)
	}
	row, err := catalog.Inspect(id)
	if err != nil {
		return err
	}
	if row.OSType != "windows" || !row.BootDeploymentReserved || slot == "V1" && row.V1Revision == 0 {
		return errors.New("请先部署 Windows 独立引导并确认所选还原点已发布")
	}
	if row.DefaultSlot == slot {
		return catalog.WithBootFiles(id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			_, err := verify(pool, instance, files)
			return err
		})
	}
	if row.WindowsMode() == "persist" {
		return errors.New("请先切回还原模式，再切换 Windows 还原点")
	}
	_, err = catalog.BeginWindowsBoot(ctx, id, slot, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		if instance.DefaultSlot != row.DefaultSlot || instance.WindowsMode() != "restore" {
			return "", systemcatalog.ErrBusy
		}
		entry, err := verify(pool, instance, files)
		if err != nil {
			return "", err
		}
		if !windowsBootEntry.MatchString(entry) {
			return "", errInstanceBootEntryMissing
		}
		if err := requireEmptyWindowsLeaf(files[systemcatalog.RoleActive]); err != nil {
			return "", err
		}
		if err := verifyInstanceChain(slot, files, false); err != nil {
			return "", err
		}
		return entry, ctx.Err()
	})
	if err != nil {
		return err
	}
	done, err := reconcileWindowsReturn(ctx, catalog, id)
	if !done && err == nil {
		return errors.New("Windows 还原点切换回执丢失")
	}
	return err
}

func reconcileWindowsReturn(ctx context.Context, catalog systemcatalog.Catalog, filter string) (bool, error) {
	pending, err := readPendingWindowsBoot(catalog.Dir)
	if err != nil {
		return false, err
	}
	signed, err := catalog.PendingWindowsBoot()
	if err != nil {
		return false, err
	}
	if signed != nil {
		if pending != nil {
			return false, errors.New("同时存在新旧 Windows 启动回执，已保留工作盘，请核对启动状态")
		}
		pending = &PendingWindowsInstanceBoot{SchemaVersion: 1, InstanceID: signed.InstanceID, Token: signed.Token, FirmwareEntry: signed.FirmwareEntry, Mode: signed.Mode, TargetSlot: signed.TargetSlot}
	}
	if pending == nil || filter != "" && pending.InstanceID != filter {
		return false, nil
	}
	id := pending.InstanceID
	row, err := catalog.Inspect(id)
	if err != nil {
		return false, err
	}
	slot := row.DefaultSlot
	if pending.TargetSlot != "" {
		slot = pending.TargetSlot
	}
	if row.OSType != "windows" || !row.BootDeploymentReserved || slot != "V0" && slot != "V1" || slot == "V1" && row.V1Revision == 0 {
		return false, systemcatalog.ErrOwnership
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if row.Activity == systemcatalog.ActivityPendingBoot {
		if pending.Mode == "restore" {
			if row.WindowsMode() == "persist" {
				return false, errors.New("启动回执与不还原策略冲突，已保留工作盘")
			}
			if err := resetVerifiedWindowsLeaf(ctx, catalog, *pending, row.DefaultSlot, slot); err != nil {
				return false, err
			}
		}
		if err := catalog.FinishVerifiedWindowsReturn(id, pending.Token, pending.Mode, func(reader io.ReaderAt) error {
			_, err := verifyWindowsReturnChain(reader, id, slot, true)
			return err
		}); err != nil {
			return false, err
		}
	} else if signed != nil || pending.TargetSlot == "" {
		return false, errors.New("Windows 启动回执与登记活动不匹配")
	}
	if err := catalog.WithBootFiles(id, func(_ string, _ systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		return verifyInstanceBootChain(slot, files)
	}); err != nil {
		return false, err
	}
	if signed != nil {
		return true, nil
	}
	if pending.TargetSlot != "" && row.DefaultSlot != slot {
		if err := catalog.SelectSlot(id, slot); err != nil {
			return false, err
		}
	}
	if err := clearPendingWindowsBoot(catalog.Dir); err != nil {
		return false, err
	}
	return true, nil
}

func verifyWindowsReturnChain(reader io.ReaderAt, id, slot string, includeActive bool) (*os.File, error) {
	section, ok := reader.(*io.SectionReader)
	if !ok {
		return nil, systemcatalog.ErrOwnership
	}
	outer, offset, size := section.Outer()
	file, ok := outer.(*os.File)
	if !ok || offset != 0 || size != section.Size() || filepath.Base(file.Name()) != activeName {
		return nil, systemcatalog.ErrOwnership
	}
	directory := filepath.Dir(file.Name())
	if !cachelayout.ValidID(id) || filepath.Base(directory) != cachelayout.WindowsDir(id) || filepath.Base(filepath.Dir(directory)) != filepath.Base(cachelayout.Systems) {
		return nil, systemcatalog.ErrOwnership
	}
	files := map[systemcatalog.Role]*os.File{systemcatalog.RoleActive: file}
	for role, name := range map[systemcatalog.Role]string{systemcatalog.RoleV0: baseName, systemcatalog.RoleV1: imagebundle.V1Filename} {
		if role == systemcatalog.RoleV1 && slot != "V1" {
			continue
		}
		parent, err := os.OpenFile(filepath.Join(directory, name), os.O_RDONLY|espReadFlags, 0)
		if err != nil {
			return nil, err
		}
		defer parent.Close()
		files[role] = parent
	}
	return file, verifyInstanceChain(slot, files, includeActive)
}

func resetVerifiedWindowsLeaf(ctx context.Context, catalog systemcatalog.Catalog, pending PendingWindowsInstanceBoot, current, slot string) error {
	var expected os.FileInfo
	var directory string
	verified := errors.New("verified Windows leaf identity")
	err := catalog.FinishVerifiedInstanceBoot(pending.InstanceID, pending.Token, func(reader io.ReaderAt) error {
		file, err := verifyWindowsReturnChain(reader, pending.InstanceID, slot, true)
		if err != nil && pending.TargetSlot != "" && current != slot {
			if _, targetErr := verifyWindowsReturnChain(reader, pending.InstanceID, slot, false); targetErr != nil {
				return targetErr
			}
			file, err = verifyWindowsReturnChain(reader, pending.InstanceID, current, true)
		}
		if err != nil {
			return err
		}
		directory = filepath.Dir(file.Name())
		if pending.TargetSlot != "" {
			if err := requireEmptyWindowsLeaf(file); err != nil {
				return err
			}
		}
		expected, err = file.Stat()
		if err != nil {
			return err
		}
		return verified
	})
	if err != verified {
		return errors.Join(systemcatalog.ErrOwnership, err)
	}
	return writeInstanceActiveLeaf(ctx, directory, slot, expected)
}

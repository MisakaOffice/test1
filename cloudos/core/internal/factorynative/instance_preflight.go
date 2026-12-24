package factorynative

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func verifyInstanceBootChain(slot string, files map[systemcatalog.Role]*os.File) error {
	return verifyInstanceChain(slot, files, true)
}

func verifyInstanceChain(slot string, files map[systemcatalog.Role]*os.File, includeActive bool) error {
	read := func(role systemcatalog.Role) (*vhdx.Info, error) {
		file := files[role]
		if file == nil {
			return nil, errors.New("未登记映像文件")
		}
		stat, err := file.Stat()
		if err != nil {
			return nil, err
		}
		return readEnvelope(file, stat.Size())
	}
	parent, err := read(systemcatalog.RoleV0)
	if err != nil {
		return fmt.Errorf("%s: %w", baseName, err)
	}
	if parent.HasPendingLog() || parent.HasParent || parent.VirtualDiskID.IsZero() || parent.DataWriteGUID.IsZero() {
		return errors.New("base.vhdx 不是独立、已正常关闭的根还原点")
	}
	parentName := baseName
	checkChild := func(role systemcatalog.Role, name string, allowPendingLog bool) error {
		child, err := read(role)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if child.Parent == nil || len(child.Parent.Entries) != 2 {
			return fmt.Errorf("%s：差分盘必须且只能引用此实例目录中的父盘，不能有备用路径", name)
		}
		// The disposable active leaf may carry an unreplayed VHDX journal after
		// an unclean Windows shutdown. Windows replays that journal when it
		// attaches the disk, so only the enrolled V0/V1 restore points must
		// remain clean before boot. Merge/compose still rejects the pending log.
		if allowPendingLog {
			err = checkDisposableNormalLineage(parentName, parent, child)
		} else {
			err = checkVersionLineage(parentName, parent, child)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		parent, parentName = child, name
		return nil
	}
	switch slot {
	case "V1":
		if err := checkChild(systemcatalog.RoleV1, imagebundle.V1Filename, false); err != nil {
			return err
		}
	case "V0":
	default:
		return errors.New("未登记有效的启动还原点")
	}
	if includeActive {
		return checkChild(systemcatalog.RoleActive, activeName, true)
	}
	return nil
}

func verifyInstanceBootFiles(target InstanceBCDTarget, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
	if instance.InstanceID != target.InstanceID || instance.OSType != "windows" {
		return errors.New("引导目标与所选 Windows 实例不符")
	}
	if len(instance.DependsOn) != 0 {
		return errors.New("此映像依赖其他实例，无法部署独立引导")
	}
	names := map[systemcatalog.Role]string{systemcatalog.RoleV0: baseName, systemcatalog.RoleV1: imagebundle.V1Filename, systemcatalog.RoleActive: activeName, systemcatalog.RoleBootConfig: "instance.bcd"}
	for _, artifact := range instance.Artifacts {
		if artifact.Role == systemcatalog.RoleDraft {
			return errors.New("请先处理此实例的更新草稿，再部署独立引导")
		}
		if want, ok := names[artifact.Role]; ok && artifact.Name != want {
			return fmt.Errorf("启动文件名与登记角色 %s 不匹配", artifact.Role)
		}
	}
	file := files[systemcatalog.RoleBootConfig]
	if file == nil {
		return errors.New("缺少实例 BCD")
	}
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	if stat.Size() <= 0 || stat.Size() > instanceBCDMax {
		return errors.New("实例 BCD 大小无效")
	}
	data, err := io.ReadAll(io.NewSectionReader(file, 0, stat.Size()))
	if err != nil {
		return err
	}
	if err := verifyRecordedBCD(data, target, instance); err != nil {
		return err
	}
	return verifyInstanceBootChain(instance.DefaultSlot, files)
}

func verifyRecordedBCD(data []byte, target InstanceBCDTarget, instance systemcatalog.Instance) error {
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	for _, artifact := range instance.Artifacts {
		if artifact.Role == systemcatalog.RoleBootConfig && artifact.SHA256 == digest {
			if err := VerifyInstanceBCD(data, target); err != nil {
				return fmt.Errorf("实例 BCD 绑定检查失败：%w", err)
			}
			return nil
		}
	}
	return errors.New("实例 BCD 内容与登记摘要不一致")
}

func verifyInstanceESPCopies(manager, copyManager, bcd []byte, target InstanceBCDTarget, instance systemcatalog.Instance) error {
	if err := checkMicrosoftEFI(manager); err != nil {
		return err
	}
	if !bytes.Equal(manager, copyManager) {
		return errors.New("实例启动管理器与本机已核验的启动管理器不一致")
	}
	return verifyRecordedBCD(bcd, target, instance)
}

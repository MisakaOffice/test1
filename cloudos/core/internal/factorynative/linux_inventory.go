package factorynative

import (
	"errors"
	"fmt"
	"strings"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxstore"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func linuxInventoryRow(pool disklayout.LinuxPoolIdentity, entry linuxstore.Row) (systemcatalog.System, error) {
	if entry.PoolPARTUUID != pool.CloudPARTUUID || entry.FSUUID != pool.FSUUID {
		return systemcatalog.System{}, errors.New("Linux 发布清单的分区或文件系统 UUID 与登记的 P3 不符")
	}
	slot := strings.ToUpper(entry.DefaultSlot)
	return systemcatalog.System{
		Instance: systemcatalog.Instance{InstanceID: entry.InstanceID, Name: entry.Name, OSType: "linux", DefaultSlot: slot, DefaultMode: entry.DefaultMode, DataDiskID: entry.DataDiskID, Version: fmt.Sprintf("%s r%d", slot, entry.Revision), LineageID: entry.LineageID},
		Source:   "linux-p3", BootState: "return-unverified", BootReason: "已读取登记 P3 上的 Linux 发布清单，未执行启动预检。要确认本次能否启动，请选择「检查启动」。", DeleteReason: "P3 清单只读。",
	}, nil
}

func linuxInventoryDetails(id disklayout.LinuxPoolIdentity, entry linuxstore.Row) *systemcatalog.LinuxInspection {
	layout := fmt.Sprintf("登记 P3：PARTUUID=%s，ext4 UUID=%s。", id.CloudPARTUUID, id.FSUUID)
	if entry.CachePARTUUID != "" {
		layout = fmt.Sprintf("引导层 P3：PARTUUID=%s（ext4 UUID=%s）；大镜像存储池 WINCACHE：PARTUUID=%s。", id.CloudPARTUUID, id.FSUUID, entry.CachePARTUUID)
	}
	return &systemcatalog.LinuxInspection{
		Layout: layout,
		Assets: fmt.Sprintf("系统 %s，谱系 %s，发布摘要 %s。清单包含 %d 个成员；本次未重新读取 kernel、initrd、root.ext4 验证内容摘要。", entry.SystemID, entry.LineageID, entry.BundleSHA256, len(entry.Members)),
		Return: "本次未核验默认引导链。「检查启动」会核对引导配置，但不证明已实际返回安装版九宫格。",
	}
}

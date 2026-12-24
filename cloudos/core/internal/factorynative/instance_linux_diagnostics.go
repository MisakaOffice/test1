package factorynative

import "clouddesktop/cloudos/core/internal/systemcatalog"

func addLinuxInspection(row *systemcatalog.System, installed bool) {
	layout := "当前根位于登记的 P3，导入目录位于 P4 WINCACHE（NTFS）。尚未绑定 Linux 实例所需的 ext4 分区；请核对其登记 PARTUUID 和文件系统 UUID，不要使用 P4。"
	if !installed {
		layout = "未确认运行于登记的 P3 安装系统；请先进入本机安装版 CloudOS，再核对 Linux ext4 实例池的登记与挂载。"
	}
	assets := ""
	switch row.BootState {
	case "assets-missing", "busy", "pending":
		assets = "目录文件布局已比对，但这不是 Linux 启动清单。"
	case "backing-invalid":
		assets = "目录文件布局与登记不匹配或无法读取，请先核对本实例的映像文件。"
	}
	row.LinuxInspection = &systemcatalog.LinuxInspection{
		Layout: layout,
		Assets: assets + "未核验各槽的 kernel、initrd、root.ext4；需提供绑定此实例的可信清单，在登记的 ext4 池逐件比对大小和摘要。",
		Return: "未检查实际加载的 GRUB、专属 grubenv 或返回配置，也没有在本次检查中验证返回安装版九宫格的证据。请核对本安装的默认引导链，并提供与其版本匹配的桌面就绪记录；测试菜单不能替代。",
	}
}

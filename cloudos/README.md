# CloudOS 终端

当前路线是在一块 SSD 上分出 ESP、MSR、CloudOS 和 NTFS 缓存区。开机进入 Electron + Vue 3 全屏选单；qcow2 管导入、版本和增量快照，微软 Boot Manager 从缓存区的固定父 VHDX 和差分子 VHDX 原生启动 Windows。个人数据盘默认不存在，由用户手动创建。Windows 桌面不经 QEMU/VNC，不需要自研启动驱动。

## 部署与验收

- **日常使用：**首页只有「启动系统」、还原模式与「快照管理」。只有一个系统时自动选中。第一次默认不还原；已开启还原时，只从指定的本机 C: 快照恢复，不动个人盘。见[简明菜单使用说明](../docs/cloudos-simple-desktop.md)。
- [单 SSD 操作指南](../docs/cloudos-single-ssd-pilot.md)：从移动介质导入、登记、启动、还原、快照与个人盘。选单上的维护角色不能代替操作系统身份。
- [介质及验收记录](../docs/cloudos-single-ssd-pilot-validation.md)：按 ISO 版本区分已验证项和限制；代码变动不会更新已下载的 ISO。
- [WinPE 维护介质要求](core/cmd/cloudos-vhdxprep/OPERATOR-MEDIA.md)及 [D15 / 128 GB 试点](../docs/cloudos-d15-128gb-pilot.md)：Windows、WinPE、D15 和终端密钥均不随 ISO 分发。
- [构建说明](builder/README.md)及[菜单排障](../docs/cloudos-kiosk-gui.md)。

## 程序入口

| 位置 | 用途 |
| --- | --- |
| `/usr/local/libexec/cloudos-install` | Go 空盘安装器。`inspect` 只读，`install` 单独要求 `--apply` 与本次核对所得的 `--confirm`。见[安装契约](core/internal/disklayout/README.md)。 |
| `/usr/local/libexec/cloudos-runtime` | 菜单使用的 Go CLI。`help` 列出命令；`native-layout --disk-gb 128` 只做容量预览，不探测或改写设备。由 Electron 或 systemd 按需调用，不是需要单独启动的守护进程。 |
| `/opt/tci/cloudos/admin-client` | 本地 GUI，源码为仓库根目录的 `cloudos-client/`，终端安装路径不变。 |
| `/usr/local/share/cloudos/windows` | `cloudos-vhdxprep.exe` 用于受信 WinPE 的离线核验，`cloudos-datamount.exe` 是用于按需挂载个人盘的 Windows 用户态服务。 |

核心 `clouddesktop/cloudos/core` 与 Guestool 是独立 Go 模块，彼此不引用；分别构建都要附带仓库根目录的 `shared/`。CloudOS 不打包或启用受管代理，不预置管理端令牌。

[Windows 自动修复服务](../guestool/cmd/cloudos-guest-repair/README.md) `CloudOSGuestRepair` 和[个人盘服务](../guestool/cmd/cloudos-datamount/README.md) `CloudOSDataMount` 的源码归入 Guestool，仍是两个独立的 Windows 本地服务，SCM 名称、协议和安装位置不变。Live/staging 默认附带个人盘程序及说明，不自动安装服务。可从 Guestool 源码构建或用 `CLOUDOS_WINDOWS_HELPERS` 指定预制目录，见[介质构建说明](builder/README.md)。

系统安装、导入、快照和启动逻辑以 Go 为准。不再安装或支持旧版 `/usr/local/bin/*.sh` 运行时、文本菜单及七分区安装样例。需要排查旧版行为时，区分[独立目标盘上的整盘兼容路径](../docs/cloudos-bare-metal-validation.md)和[直接 qcow2 引导实验](../docs/cloudos-layered-boot.md)：它们都不是单盘 VHDX 失败时的自动回退。实验固件/驱动代码及历史验收证据保留，但不列入标准新构建的依赖。

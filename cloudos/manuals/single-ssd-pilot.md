# CloudOS 单 SSD 原生 Windows 试点

日常使用请看[启动系统与快照](cloudos-simple-desktop.md)。下文是管理员部署指南，不是开机启动步骤。

本路线在 Windows 启动时使用微软 Boot Manager 和虚拟磁盘驱动，不运行虚拟机、不经 VNC，也不要求 CloudOS 自研 `.sys` 的签名。这里的“准备桌面”是在已登记的 NTFS 卷上创建文件，**不是向物理盘写入整个 qcow2**。安装空盘、准备桌面和还原工作层是彼此独立的操作。只把经过冷启动验收的终端组合用于试点；构建成功、BCD 回读和能挂载 VHDX 均不能替代桌面验收。

## 安装前

- `cloudos-runtime native-layout --disk-gb 128` 只做预览：512 MiB ESP、16 MiB MSR、12 GiB ext4、约 106.7 GiB NTFS。128 GB 不等于 128 GiB；保留 D15 原始 70.12 GiB 虚拟几何时，不能同时保证父、子盘和分页增长。须先在副本中部署为较小的 Windows 系统卷，不要截断原盘。36 GiB 是试点目标，不是 Windows 通用配置。
- `cloudos-install preview` 和 `cloudos-install fixture` 不用于写物理盘。实际安装先运行 `cloudos-install inspect --target <专用空盘> --source-root <完整只读底座挂载点> --cloud-gib <容量>` 查看影响和确认令牌；无备份、来源不明或系统盘已非空不要继续。注册表、NVRAM、已有用户盘不属于 ISO 构建操作。Live 介质本身不会登记为可启动的终端。
- 单盘安装后的固定挂载点：P3 `/`，P1 `/boot/efi`，P4 `/mnt/cloudos-wincache`。磁盘和分区使用 GPT GUID 锁定。`/etc/tci/native-vhdx.json` 须由 root 持有、0600；字段模板位于 `/usr/local/share/cloudos/native-vhdx.example.json`。空串、示例牌号和 Live 的 overlay 根都不能作为启动凭据。
- 单盘试点 ISO 的 `/live/filesystem.squashfs` 是完整安装源，不是增量补丁。在 Live 中用 `readlink -e /run/live/rootfs/filesystem.squashfs` 得到实际目录，再用 `findmnt --mountpoint <实际目录>` 确认它是独立只读的 SquashFS，把**该挂载点**填给 `--source-root`。本次 Debian Live 的 `inspect` 核验通过的路径是 `/usr/lib/live/mount/rootfs/filesystem.squashfs`。不要填别名、Live 根 `/` 或一个补丁层。持久底座预置锁定密码的 `tci` 菜单账号，不提供共享登录口令，也不把它当成个人盘用户。
- 首次开机列表为空是正常的，ISO 不自带 Windows。可直接点「单盘部署指南/容量预览」，查看 128/256 GB 的四分区布局；这是按标称容量计算的预览，不探测或改写磁盘。选择镜像、安装或准备系统不在这个入口执行。
- **空盘安装和日常桌面操作是两件事。** 空盘安装要从可信介质运行 `inspect`，再次比对物理盘序列号、容量、备份和确认令牌后才执行 `install`。`layout: installed` 只说明磁盘文件已写好；`bootRegistration: unconfigured` 表示还需在目标机登记启动项，不要在开发机或宿主 Windows 操作。

## 桌面与还原

**父盘路径有一项经过冷启动对照的调整。** 固定父盘与活动子盘放在 P4 的同一目录：`\CloudOS\Boot\base-<base_key>.vhdx` 和 `\CloudOS\Boot\active.vhdx`。子盘记录同目录相对文件名。不要按旧计划写成跨目录的 `..\Bases\…`：在 Windows 10 LTSC 测试中，WinPE 能附加，但无光盘冷启动连续报告找不到父盘。现有旧布局应先保全文件再离线迁移，不能直接覆盖工作盘。

正式离线工具仅接受**英语 x64 UEFI ADK WinPE、单独且可识别的 GPT 维护介质**，需要 WinPE-WMI 和 WinPE-SecureStartup。普通安装 ISO 的 PE、未能证实启动来源的光驱或本机 Windows 不满足这条保护。详见 [WinPE 工具说明](../cloudos/core/cmd/cloudos-vhdxprep/README.md)。

1. 从「添加镜像」确认导入移动介质上的 `.qcow2`，或使用已登记的维护仓库。仓库可配置为 `systems_dir`；为 128 GB 终端预制作小容量派生基线，用独立仓库存放历史。导入或发布期间须连接该仓库。在已登记的终端，打开镜像卡的「单盘原生桌面」，选择桌面与角色，在本机确认「准备原生桌面」。角色只决定所选工作层，不授予系统权限。首次转换为固定父盘，此后使用已缓存的文件。不要扩大现有 sudo 规则或给共享 `tci` 账号绑定个人盘。
2. Windows 准备工具和个人盘服务是两件事。用匹配的合法 x64 UEFI WinPE，在目标 SSD 上只读附加 `\CloudOS\Boot\active.vhdx`，查明 ESP、P4 及子盘内部 Windows 卷的真实 GUID 和当前盘符。`cloudos-vhdxprep.exe register` 默认只检查；`--disk-guid`、`--esp-partuuid`、`--cache-partuuid`、`--windows-partuuid`、`--esp`、`--cache`、`--windows`、`--base-version` 的准确拼法以 `--help` 为准。`--base-version` 填准备返回的 `base_key`，不是桌面名。只有现场核对后才使用 `--apply --confirm-disk <同一磁盘GUID>`。工具回读目标 ESP 的默认加载器和 `device`/`osdevice` 再写回执。
3. 运维者在目标固件登记同一 ESP 上的 CloudOS 与微软加载器，并把实际 `Boot####` 的四位十六进制数分别写入配置 `cloud_boot`、`windows_boot`。CloudOS 须为当前入口及默认顺序首项。CloudOS 只设置并回读一次 `BootNext`，不改永久默认，不自动重试整盘物化。Windows 正常关机后再开机回菜单。Windows 或固件升级后若 BCD/EFI 摘要发生变化，重新离线核验，不要手工改摘要。
4. 默认保留 C:。手动还原只换当前子盘；设 `restore_guest_on_start: true` 只对访客执行进入前还原。`admin` 工作层不参与访客还原。关闭 Windows 休眠和快速启动；开始过 Windows 会话后，要替换系统层须有 `approve-offline` 出具的、与当前活动文件 SHA-256 匹配的脱机回执。**当前保守流程需要 WinPE 取得该证据，没有回执不会假装一键还原成功。** 不变更既有工作盘的同角色普通启动无需导出整盘。

## 可选的个人盘

- 默认没有盘。CloudOS 只接受 root 登记的独立 Linux 用户 UID、`owner_id`、明确的 Windows 交互登录 SID、允许的 `systems`。`bindings` 中一个 SID 只能绑定一次。共享无认证 `tci` 账号、访客或仅在界面选择 `user` 都不是身份，故共享 kiosk 上默认只开放 C:。个人模式须从已认证的独立帐号启动受控菜单或操作受限命令；不要给普通用户放开整个 root 运行时。
- 用户手动创建时才会写入 P4 `\CloudOS\UserData\<owner-id>\<disk-id>.vhdx` 和 P3 的注册清单。容量以 GiB 输入；128 GB 上 8 GiB 是建议值，不是承诺。系统分页、恢复空间以及别的个人盘尚可增长的容量不能用完。
- Live/staging 默认附带 `cloudos-datamount.exe` 和 `datamount.md`，不会自动安装。也可从 [Guestool 的 Windows 本地服务包](../guestool/README.md)取得这两个文件；包内 `install.ps1` 只安装 `CloudOSGuestRepair`，不能用于个人盘。两项本地服务都不需要管理代理。
- 基线中预置 `cloudos-datamount.exe` 为 `CloudOSDataMount` Windows 用户态 LocalSystem 服务；安装到普通用户不可更改的目录。Linux 的 `handoff_key_hex` 与 `Windows\System32\CloudOS\datamount.json` 的 `key_hex` 使用同一终端独有的 32 字节随机密钥。Windows 配置另含 `cache_partuuid`，凭据不写入 ISO、仓库、日志或 GUI。配置、宿主 VHDX、内部 NTFS 权限按[个人盘服务说明](../guestool/cmd/cloudos-datamount/README.md)设置。服务拒绝未核验的 ACL，不会为了挂载自行放宽权限。
- 有盘才签发限时单次选择；Windows 核验登录 SID、VHDX 和 GPT 分区，确认 D: 空闲后才挂载。没有盘、盘坏、登陆了其他人、D: 已占用，不能冒用别人或重格式化。桌面/文档仍在 C:，要保留的文件请放到 D:。单盘不同文件不是备份。

## 新增快照与发布

在管理员工作层更新 Windows 后完整关机，先用 `cloudos-vhdxprep.exe export` 把**该虚拟子盘**的微软完整视图导出为 P4 `\CloudOS\Export\<名称>\view.raw` 和回执，不导出宿主或个人盘。导出与发布都要额外暂存空间；128 GB 上较大桌面可能无法导出，不能挪用个人数据或承诺所有场景都能在本机完成。

随后在原生桌面页选「命名快照」或「发布」，填同一个名称。Go 核对角色、版本、磁盘身份、子盘指纹和导出摘要，以 64 KiB 块比较原始视图和父版本。变化块才写入新 qcow2；原非零块变成零也记录。独立 `qemu-img compare` 和 `check` 成功才更新清单；命名快照不改默认，发布才改；达到深度上限创建独立检查点。历史版本可重新准备，但本地启动链始终是一个固定父盘和一个活动子盘。不要把 `.raw` 或私有 Windows 内容加入交付 ISO。

## 验收底线

先在仅挂一块全新可丢弃磁盘的测试台上移除安装介质，验证 Windows 真实进入桌面且 C: 的标记位于活动子盘。再验证还原 C:、D: 标记不变、不同用户隔离、发布 v2 后 v1/v2 均可启动、重启默认回 CloudOS。D15、微软基准和物理设备的结果分开记录。微软推荐差分 VHDX 用于开发测试；不把本试点标作生产认证。

单盘微软 Windows 10 Enterprise LTSC 对照已进入 Explorer，并在正常关机后离线确认：C: 桌面标记仅在子盘，固定父盘的 SHA-256 前后一致，见[取证记录](single-disk-native-lab-diagnosis.md)。这不是 D15 的原生启动证明。D15 旧版整盘写入曾在 VMware 到达桌面，但其原有 BCD 指向内部 GPT 分区，不能直接当成本流程的外层 BCD；128 GB SSD 要先用合法 WinPE 在副本上派生较小基线。原始 qcow2 不应被缩小或覆盖。

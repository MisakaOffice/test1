# CloudOS GUI：P3 ext4 本盘载荷

此工具处理普通文件，不分区、不格式化、不挂载、不操作 VM 或 NVRAM。它复用已验证的 Debian amd64 完整 GUI 根及配套内核和 initrd，保留 Linux 数字 UID/GID、权限、符号链接和普通文件硬链接。产物不是 ISO、WinPE、整盘镜像或 Live overlay。

## 单次预备启动（实验，默认关闭）

新底包提供 `cloudos-ready@.service`，配套新版 runtime 使用。仅限安装版、已部署独立引导、无个人盘的 Windows 还原实例。管理员可在隔离终端执行 `systemctl start cloudos-ready@<32位小写十六进制实例ID>.service`，通过该服务的 journal 看到 `restore-ready` 才表示本轮就绪。不要同时启动多个实例的预备服务；不要用工厂桌面 ID 代替实例 ID。旧底包仅叠加 runtime 不会自动安装该模板。没有新增桌面 sudo 权限或联网端口。

预备会先按现有回执结算上次启动，然后在私有只读挂载及独占锁内对全部登记文件校验 SHA-256。校验期间其它需要同一把锁的操作可能提示忙；当前系统选单不显示就绪状态。就绪窗口最多 120 秒，整个预备任务最多 8 分钟；超时不签发启动。用户仍需从原选单点击对应实例的「启动系统」。选择其它实例或不还原模式时，已就绪的任务释放锁，按普通路径重新校验。一次性 BootNext 写入在干净卸载和设备复核之后，常规 BootOrder 不变。

本功能不修改固件 Timeout，不清理分页文件，不跳过空间检查。已就绪后的点击成绩不等于冷启动或任意时刻点击成绩。测试记录见仓库外文档目录中的 `qa/cloudos-ready-logo-2026-12-17.zh-CN.md`（本机 `E:\CloudOS-docs`）。

## 产物接口

`package` 从 `--helper` 所在目录读取标准构建的 `cloudos-factory.efi` 和 `cloudos-factory.efi.sha256`。两者均不存在时保留旧包行为；若存在则必须成对，校验未签名工厂 PE、摘要及 helper 中的摘要标记后，以 `root:root 0644` 放入 P3 的 `/usr/local/libexec/`，记录在 `inputs`。该检查仅用于发现误搭配，不能认证外部 helper；只用可信冻结构建。不会把未签名应用写入 `esp/`，不放宽原有签名引导文件检查。

| 产物 | 用途 |
| --- | --- |
| `base/p3-root.tar.gz` | 归档内容就是 P3 的 `/`，其中 `/boot/cloudos-gui/vmlinuz` 和 `/boot/cloudos-gui/initrd.img` 直接供 GRUB 加载。没有设备登记、特权 runtime/helper 或 QA 探针；底包单独不能启动 Windows。 |
| `product/p3-update.tar.gz` | 叠加到解包后的 P3 根：`/usr/local/libexec/cloudos-runtime`、`/usr/local/libexec/cloudos-factory-native`（均 `root:root 0755`）、`/etc/tci/factory-native.json`（`root:root 0600`）和按登记系统 ID 限定命令与参数的 sudoers。 |
| `lan-first-install/p3-update.tar.gz` | 用于尚无 Windows 映像的已安装 CloudOS。提供本机首装登记策略、可信 Windows 启动文件和同传客户端，不预置 `factory-native.json`。 |
| `qa/p3-update.tar.gz` | **替代** `product` 的更新包。除了同一产品文件，还显式启用验收探针；不可发给生产。 |
| `*/esp/EFI/CloudOS/` | 将 `esp/` 的内容合入现有 ESP，注册 `\EFI\CloudOS\shimx64.efi`。保留 `EFI/Microsoft`、其它 EFI 目录以及现有 Windows Boot Manager。 |
| `*/manifest.json`、`*/SHA256SUMS` | 核对输入/输出。更新包的 `baseManifest` 是对应 `base/SHA256SUMS` 的哈希，防止误搭配。 |

`--p3-uuid` 是 **ext4 文件系统 UUID**，不是 GPT PARTUUID 或磁盘 GUID。离线 writer 必须创建相同 UUID；GRUB 的 `search --fs-uuid`、内核的 `root=UUID=…` 与 `/etc/fstab` 共用此值。本次交付为 `c0d00512-6d4d-4fd1-8b00-182020261804`。根挂载为真实 ext4，`/var/lib/cloudos-factory-native` 与 `/` 在同一设备并持久保存。ESP 有 Debian 签名 UEFI 文件；目标固件的签名信任/吊销策略仍须在现场验证。启动时不要同时挂入其它带 `/.disk/info` 的启动 ISO；不得用设备顺序覆盖 EFI BootOrder/BootNext。

## 从冻结文件重跑

从 `cloudos-client/` 的本轮构建冻结客户端；终端仍安装到 `/opt/tci/cloudos/admin-client`。Go 工具来自 `cloudos/core/`，不需要 Guestool。底包不继承旧代理、配置或启用链接，保留 `cloudos-agent.service` 到 `/dev/null` 的 mask。P3-only 更新不改服务；升级旧机时先确认旧服务归属并备份，按升级策略停用，不改受管 Windows/Linux 的代理。

需要 Python 3.11+，及能读 ISO9660 的 `bsdtar`（Windows 的 `tar.exe` 可用）。仅构建 `base` 需要 `PySquashfsImage==0.9.0` 和 `zstandard`；装在私有 `--target` 目录，再设置 `PYTHONPATH`。使用已记录 SHA-256 的配套 ISO 和完整 GUI SquashFS；没有完整 Xorg/Electron 或内核 ABI 不同的来源会被拒绝。`--client` 只读取冻结目录的 `package.json` 和 `out/`，不会在仓库编译，也不复制源码或 `node_modules`。该目录须包含产品方已编译的简版 Electron 客户端及 factory 协议。对于带有未支持的文件扩展属性的其它底座，构建失败而不是默默丢失它们。

```powershell
$tool = 'D:\CloudDesktop\cloudos\builder\gui-native-media\package.py'
$out = 'E:\CloudOS-GUI-Native-Media'
python -B $tool base --iso $Iso --iso-sha256 $IsoSha --squashfs $SquashFS `
  --squashfs-sha256 $SquashSha --client $FrozenClient --tar tar.exe `
  --p3-uuid c0d00512-6d4d-4fd1-8b00-182020261804 --kernel-release 6.1.0-57-amd64 --out "$out\base"
python -B $tool package --base "$out\base" --profile "$Frozen\factory-native.json" `
  --runtime "$Frozen\cloudos-runtime" --helper "$Frozen\cloudos-factory-native" --out "$out\product"
python -B $tool package --base "$out\base" --profile "$Frozen\factory-native.json" `
  --runtime "$Frozen\cloudos-runtime" --helper "$Frozen\cloudos-factory-native" `
  --qa-probe "$Frozen\cloudos-gui-acceptance" --qa-unit "$Frozen\cloudos-gui-acceptance.service" `
  --qa-logs --out "$out\qa"
python -B $tool verify "$out\base"
python -B $tool verify "$out\product"
python -B $tool verify "$out\qa"
```

`$Iso` / `$SquashFS` / `$FrozenClient` / `$Frozen` 由维护者指向实际冻结路径。`package` 以外部交付的二进制和 profile 为准，不实现或执行它们。输出必须是新目录；更新 runtime、helper 或 profile 时复用 `base`、换一个输出目录，勿覆盖之前的验证记录。若从 QA 切回生产，请重新用干净底包组装，而不是把 `product` 覆盖到 QA 根上；覆盖不会删除已注入的 QA 文件。

### 空映像机局域网首装

对已经安装 CloudOS P3、拥有空白 NTFS WINCACHE、且无 Windows EFI 入口的目标机，使用专用更新包（不传 `--profile`）。用本机的 `machineUuid`、`diskGuid`、`espPartUuid`、`cachePartUuid` 绑定目标；`systemId` 必须与要接收的系统匹配。`templateDiskGuid`、`templateEspPartUuid`、`templateCachePartUuid` 是可信 BCD 模板中的标识。策略还包含 `schemaVersion: 1`、`name`、`bootManagerSha256` 和 `bcdTemplateSha256`。两个摘要必须是 64 位小写十六进制，分别与打包的 `bootmgfw.efi` 和 `BCD` 完整字节一致。启动文件由维护者从可信本地来源提供，不从同传发送端接收。

```powershell
python -B $tool package --base "$out\base" --runtime "$Frozen\cloudos-runtime" `
  --helper "$Frozen\cloudos-factory-native" --lan-first-install "$Frozen\lan-first-install.json" `
  --lan-boot-manager "$Frozen\bootmgfw.efi" --lan-bcd-template "$Frozen\BCD" `
  --lan-client $FrozenClient `
  --out "$out\lan-first-install"
python -B $tool verify "$out\lan-first-install"
```

首装前给网卡配置可用的同网段 IPv4，在终端手动进入接收模式。在本机界面核对发送端指纹和预览，确认后才接收，不再需要一次性操作员授权。新版首装包预置指定系统 ID 的启动、映像维护和移动盘命令，以及固定 LAN 动词。登记完成前，运行时不允许从旧登记启动、更新已发布映像或进入发送模式；写盘仍需通过本机目标和映像完整性检查。安装提交后退出同传，刷新首页即可使用完整界面，不必手工修改 sudoers。旧的仅接收策略不会自动升级，应换用新版首装包；若已完成安装，请走已登记终端更新流程，不要重新首装。

## 离线交给装盘者

### 已装机 P3-only 更新

如果目标已安装 CloudOS 且必须保持现有引导链，使用 `package --install-scope p3-only --target-p3-uuid <实测 ext4 UUID>`（保留其余 `package` 输入参数、使用新的 `--out`）。`--base` 仍须通过核验；`baseManifest` 和 `baseRootFilesystemUuid` 仅记录构建输入来源，不能用于寻找目标卷。`rootFilesystemUuid` 是唯一的目标文件系统 UUID 绑定，不能用 GPT PARTUUID 代替。先从确信属于目标的 P3 读取 UUID，再运行 `verify <制品目录> --expected-p3-uuid <实测 ext4 UUID>`，不匹配则停止。安装时仍须独立核对目标磁盘、P3 PARTUUID 和设备登记身份。

该模式只输出 `p3-update.tar.gz`、`manifest.json` 和 `SHA256SUMS`，没有 ESP、`fstab`、内核、initrd 或系统服务；不接受 QA 探针。归档含应用和工具，以及授权所需的整份 `etc/sudoers` 和对应登记配置。更新已登记目标时，先核对现有 `factory-native.json` 与 manifest 中的登记文件哈希一致。若使用首装变体，预置的 Windows 启动资产只落到 P3 的 `/etc/tci/lan-first-install-boot`，不会写入 ESP。保持数字属主和权限，并用 `--no-overwrite-dir` 保留现有目录权限；不要同时应用底包或 ESP，不要格式化、改 UUID 或替换引导文件。

将支持恢复的 GUI 与 runtime 一起打包，P3 策略仅授权固定命令 `cloudos-runtime maintenance pool-recover`。已安装系统从首页确认未决事务，Linux 更新中断时从实例的「检查启动」进入恢复；恢复不要求插入移动盘或通过新增映像的空间预检。主菜单和只读刷新不会执行恢复。

双池 Linux 运行时需要配套的 `cloudos-linux-root` 和 `cloudos-linux-shutdown`。使用 `--linux-helpers <目录>` 指定两个 Linux amd64 Go 二进制所在目录。新版多系统 runtime 与 `--systems-helper` 一起打包时默认从该文件的同级目录读取，两者须同时存在。旧更新包没有这两个文件时，不能据此认定 WINCACHE 导入与同传可用。

### 新装系统的底包及 ESP

验证哈希后，先将 `p3-root.tar.gz` 解入**空的、与源根不同的** Linux 私有目录，再解入选定的 `p3-update.tar.gz`。若使用 GNU tar，由可信维护者以 `--numeric-owner --same-permissions -xzf` 解包；不要在 Windows 用 ZIP 或 NTFS 中转解包，避免丢失 Linux 元数据。离线 writer 安装这些内容时需保留相同元数据；可用 `mke2fs -d` 在已经核实大小的新裸文件中构建 ext4，或由已有的 writer 直接落到确认过的 P3 区域。此工具不提供盘写入命令。应用更新前，核对 P3 的目标区间、格式 UUID、profile 绑定和 `baseManifest`；写盘/ESP 后回读。

## 真机验收

1. 由装盘者注册 CloudOS 入口并使其成为默认，保留 Windows 原 EFI 入口。在无光盘启动路径下冷启，确认真实 Electron 简版首页和产品状态；GRUB、文字登录或仅显示窗口进程不算通过。
2. QA 包仅让 `tci` 探针使用 `dialout`、`/dev/ttyS1` 与 X11 `:1`。不在 `ttyS1` 配置 getty 或内核控制台；无 SSH/VNC，也没有串口 shell。使用独立 named pipe 在前台执行 `snap` 并核对画面，由验收者指定实际按钮坐标、输入一次 `click X Y`。本工具不实现或调用输入，不篡改按钮，也不自动点击。
3. 保存真实 PNG 以及实际 Windows 启动证据。`--qa-logs` 仅开启 Electron 启动详细日志和持久 journal，可由装盘者的受信维护过程导出 `journalctl -b -u cloudos-gui-session -u cloudos-gui -u cloudos-gui-acceptance`，以及 `journalctl -t cloudos-factory-native`。记录 BootNext 只是中间证据；只有实际进入新的 LTSC 才算通过。关闭 Windows 后应回到默认 CloudOS。

应用和 X11 都由非 root `tci` 启动；不会向 Electron 传入旧的 `ELECTRON_DISABLE_SANDBOX` 兼容变量。X11 在根文件系统重挂载和 logind 就绪后启动，Electron 等待同一账户通过 X11 授权检查。QA 探针不获得 sudo 或其它特权。构建与静态回读不替代实际固件、X11 或点击验收。

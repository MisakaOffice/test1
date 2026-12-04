# CloudOS GUI：P3 ext4 本盘载荷

此工具处理普通文件，不分区、不格式化、不挂载、不操作 VM 或 NVRAM。它复用已验证的 Debian amd64 完整 GUI 根及配套内核和 initrd，保留 Linux 数字 UID/GID、权限、符号链接和普通文件硬链接。产物不是 ISO、WinPE、整盘镜像或 Live overlay。

## 产物接口

| 产物 | 用途 |
| --- | --- |
| `base/p3-root.tar.gz` | 归档内容就是 P3 的 `/`，其中 `/boot/cloudos-gui/vmlinuz` 和 `/boot/cloudos-gui/initrd.img` 直接供 GRUB 加载。没有设备登记、特权 runtime/helper 或 QA 探针；底包单独不能启动 Windows。 |
| `product/p3-update.tar.gz` | 叠加到解包后的 P3 根：`/usr/local/libexec/cloudos-runtime`、`/usr/local/libexec/cloudos-factory-native`（均 `root:root 0755`）、`/etc/tci/factory-native.json`（`root:root 0600`）和按登记系统 ID 限定命令与参数的 sudoers。 |
| `qa/p3-update.tar.gz` | **替代** `product` 的更新包。除了同一产品文件，还显式启用验收探针；不可发给生产。 |
| `*/esp/EFI/CloudOS/` | 将 `esp/` 的内容合入现有 ESP，注册 `\EFI\CloudOS\shimx64.efi`。保留 `EFI/Microsoft`、其它 EFI 目录以及现有 Windows Boot Manager。 |
| `*/manifest.json`、`*/SHA256SUMS` | 核对输入/输出。更新包的 `baseManifest` 是对应 `base/SHA256SUMS` 的哈希，防止误搭配。 |

`--p3-uuid` 是 **ext4 文件系统 UUID**，不是 GPT PARTUUID 或磁盘 GUID。离线 writer 必须创建相同 UUID；GRUB 的 `search --fs-uuid`、内核的 `root=UUID=…` 与 `/etc/fstab` 共用此值。本次交付为 `c0d00512-6d4d-4fd1-8b00-182020261804`。根挂载为真实 ext4，`/var/lib/cloudos-factory-native` 与 `/` 在同一设备并持久保存。ESP 有 Debian 签名 UEFI 文件；目标固件的签名信任/吊销策略仍须在现场验证。启动时不要同时挂入其它带 `/.disk/info` 的启动 ISO；不得用设备顺序覆盖 EFI BootOrder/BootNext。

## 从冻结文件重跑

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

## 离线交给装盘者

验证哈希后，先将 `p3-root.tar.gz` 解入**空的、与源根不同的** Linux 私有目录，再解入选定的 `p3-update.tar.gz`。若使用 GNU tar，由可信维护者以 `--numeric-owner --same-permissions -xzf` 解包；不要在 Windows 用 ZIP 或 NTFS 中转解包，避免丢失 Linux 元数据。离线 writer 安装这些内容时需保留相同元数据；可用 `mke2fs -d` 在已经核实大小的新裸文件中构建 ext4，或由已有的 writer 直接落到确认过的 P3 区域。此工具不提供盘写入命令。应用更新前，核对 P3 的目标区间、格式 UUID、profile 绑定和 `baseManifest`；写盘/ESP 后回读。

## 真机验收

1. 由装盘者注册 CloudOS 入口并使其成为默认，保留 Windows 原 EFI 入口。在无光盘启动路径下冷启，确认真实 Electron 简版首页和产品状态；GRUB、文字登录或仅显示窗口进程不算通过。
2. QA 包仅让 `tci` 探针使用 `dialout`、`/dev/ttyS1` 与 X11 `:1`。不在 `ttyS1` 配置 getty 或内核控制台；无 SSH/VNC，也没有串口 shell。使用独立 named pipe 在前台执行 `snap` 并核对画面，由验收者指定实际按钮坐标、输入一次 `click X Y`。本工具不实现或调用输入，不篡改按钮，也不自动点击。
3. 保存真实 PNG 以及实际 Windows 启动证据。`--qa-logs` 仅开启 Electron 启动详细日志和持久 journal，可由装盘者的受信维护过程导出 `journalctl -b -u cloudos-gui-session -u cloudos-gui -u cloudos-gui-acceptance`，以及 `journalctl -t cloudos-factory-native`。记录 BootNext 只是中间证据；只有实际进入新的 LTSC 才算通过。关闭 Windows 后应回到默认 CloudOS。

底包保留原先用于该 Debian/Electron 组合的 `ELECTRON_DISABLE_SANDBOX=1` 兼容设置，但应用和 X11 都由非 root `tci` 启动；QA 探针不获得 sudo 或其它特权。构建与静态回读不替代实际固件、X11 或点击验收。

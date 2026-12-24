# CloudOS Layer Disk（Windows x64，开发件）

原创 Storport 虚拟 miniport。INF 只匹配固件链载期间声明的 `ACPI\CLOS0001`，使用 `SCSIAdapter`、`StartType=0` 和 `SCSI Miniport` 加载组；不创建 ROOT 设备。输出是未签名的 `.sys`、`.inf` 和调试 `.pdb`，没有 `.cat`，**不是可部署或可直接 DISM 注入的已签名驱动包**。随 ISO 附带时仅放在隔离的 `dev-only` 目录，不自动安装或加载。

## 构建与宿主测试

在项目根目录使用 PowerShell 7、Python 3 和项目已有 Zig 0.15.2 的 Clang/LLD：

```powershell
pwsh -NoProfile -File .\cloudos\windows\layerdisk\build.ps1 -GetKits
pwsh -NoProfile -File .\cloudos\windows\layerdisk\test.ps1
```

`-GetKits` 从 Microsoft 官方 NuGet 拉取并校验固定版本 `10.0.26100.4204` 的 `Microsoft.Windows.WDK.x64`、`Microsoft.Windows.SDK.CPP` 和 `Microsoft.Windows.SDK.CPP.x64`，只将所需文件解包到 `.tmp/layerdriver-tools`。已有解包内容可省略 `-GetKits`。外部工具可通过 `-Zig`、`-Python`（构建）、`-QemuTools`（测试）指定。用 `-OutputName` 把复建结果写到另一个同级目录。没有系统 SDK 安装步骤，不改证书、Secure Boot、BCD 或启动选项。

构建会运行 Microsoft `InfVerif /w`、`InfVerif /h`，检查 PE32+ x64 Native 入口、校验和、重定位、GS、ASLR、NX、无可写执行节和内核导入，并在 `dev-only/SHA256SUMS.txt` 列出成品 SHA-256。`InfVerif /h` 只是 INF 规则检查，不是签名。用同一工作区、工具与源文件复建时，`.sys` 不嵌入输出目录；`.pdb` 可能受调试路径影响。

宿主测试运行 SCSI、固件四行配置和 `CLHB` 记录测试；另用 `qemu-img` / `qemu-io` 创建临时三层 QCOW2。通过同一 SCSI 数据面及实际 `cq_rw` ABI 从父链读，跨簇写并刷新活动层后重开验证；检查叶盘并对比两只父盘的 SHA-256。只使用这两个 QEMU 文件工具，不启动 VM，也不加载驱动。

## 交接与运行边界

- Windows 10 2004（build 19041）及以上 x64 是构建目标，不代表这些版本均已启动验证。只发布一个固定磁盘 LUN，512 B 逻辑块，每请求最多 64 KiB。支持 READ/WRITE(10/16)、READ CAPACITY(10/16)、SYNCHRONIZE CACHE(10/16)、INQUIRY/VPD、MODE SENSE(6/10)、REQUEST SENSE、REPORT LUNS、TEST UNIT READY、VERIFY(10/16，无 BYTCHK)、START STOP UNIT；写成功前驱动要求后端 flush。不通告 UNMAP/TRIM、休眠或 crash-dump 支持。
- 目标镜像离线配置 `Services\CloudOSLayerDisk\Parameters\HandoffPartition` 为专用测试 ESP 的非零、无括号、小写 GPT **分区** GUID（`REG_SZ`）。后台从该 FAT ESP 固定读取 `\EFI\CloudOS\layerboot.cfg`，用同一固件解析器要求 `protocol=1`、`volume`、`dir`、`image` 四行和 LF。必须经 `AuxKlibEnumerateSystemFirmwareTables` 和 `AuxKlibGetSystemFirmwareTable` 取得唯一 `CLHB`，对注册表 GUID、数据卷 PARTUUID、路径和叶文件做逐字段核对；无表、重复表或不匹配不会打开活动层写句柄。
- 通过 Windows 存储卷接口及 GPT `PartitionId` 找盘，不使用盘符、卷 GUID 别名或备用文件位置。数据卷必须是独立的本地 GPT NTFS basic-data 分区，有明确的单一磁盘 extent；拒绝当前 Windows 启动/系统盘、远程及 Windows 报告为虚拟或不受支持的存储总线。若 Windows 无法提供启动盘身份或未枚举出所需卷，不放行。专用 ESP 可与 NTFS 测试分区共用测试数据盘，前提是该磁盘不是 Windows 报告的启动或系统盘。
- 只允许受限 ASCII 组件、同目录的父名、固定卷；拒绝重解析点和多硬链接层文件，核对文件 ID，父层只读，活动层不共享写入或删除。当前共享写入核心要求清洁、等大小的实际 L2/L1/L0 链和支持的 QCOW2 元数据（64 KiB、16-bit refcounts；压缩、加密、外部数据、扩展 L2、内部快照、位图不支持）。镜像目录应由管理员控制；`CLHB` 约束选中路径，不是内容签名。
- PnP 初始化只建立非分页队列和后台系统线程，不等待文件系统。只有实际卷、文件链和写入后端均打开后才发 `BusChangeDetected`；找不到就不枚举 LUN。启动探测约 30 秒重试窗口（不含底层同步 I/O 耗时），不是保证；复位会归还 SRB，但已下发的叶文件 I/O 可能完成，不承诺回滚。
- **未验证 Windows 内核枚举、启动存储接管或桌面启动。** `CLHB` 在目标 Windows 可见、ESP/NTFS 接口在启动临界时刻已可打开，且 boot LUN 在 Windows 查找启动卷前完成枚举，都是待隔离验证的硬条件。若文件系统或 PnP 要等待该 LUN，单靠 `StartType=0` 无法打破循环；没有假的容量/就绪、同步等待启动回调、或绕开卷/固件检查的回退。未验收普通分层启动，不支持分页文件、休眠、崩溃转储或快速启动的验收场景。

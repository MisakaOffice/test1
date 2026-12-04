# CloudOSLayer x64 UEFI 交接

## 构建和验收

需要 GNU Make、Clang、LLD，以及同仓库的 `../qcow2/qcow2.c` 和 `../qcow2/qcow2.h`。固件不链接操作系统运行库，不依赖 EDK2 或 gnu-efi，也不包含厂商代码。Windows 可以使用原生 LLVM/MinGW 工具链，无需安装 Windows SDK。需要直接调用 COFF 链接器时，传 `LLD=lld-link`。

```sh
make -C cloudos/firmware/uefi
make -C cloudos/firmware/uefi verify
```

只部署 `build/CloudOSLayer.efi`。`build/CloudOSLayerDisk.efi` 是从本目录源码构建、嵌入应用的 boot-service 驱动，不需部署为第二个文件。`verify` 另外需要宿主 C 运行库和 Python 3；它运行配置、源分区筛选、FAT、NTFS、qcow2 读块与卸载宿主测试，再检查两个 PE32+ 制品的 x64 机器类型、子系统、入口、重定位、导入表和嵌入关系。它包含合成 NTFS 的真实 64 位偏移检查，不运行 VM。

另可在 Windows 用 PowerShell 7 运行 `pwsh -File ./test_ntfs_formatted.ps1 -Tools ./build/tools`，用 DiscUtils 0.16.13 格式化一个普通镜像文件，并读取真实 NTFS 的嵌套目录、外部索引和普通非驻留文件。把 NuGet 的 `DiscUtils.Streams`、`DiscUtils.Core`、`DiscUtils.Ntfs` 依次解压到 `build/tools/discutils.<组件名小写>.0.16.13/`，保留各自的 `lib/net5.0/`。加 `-Large` 会临时创建 **6 GiB** 镜像，检查实际位于 4 GiB 以上的数据；应事先留出至少 6 GiB 空间。这只是可选宿主测试依赖，不链接到 EFI，也不挂载宿主卷。实际 `>4 GiB` qcow2 + OVMF 启动由独立探针验收。

本次验收制品 `CloudOSLayer.efi` 的 SHA-256 为 `a7e5331b6abceb2b65b1d3724f3a00e5f9267ac853c5b340f439cf701d44c3df`。独立 OVMF 探针报告 NTFS **4/4**（三层链和 `>4 GiB` 文件内偏移、错误 PARTUUID、ESP 当源、稀疏文件），FAT 回归 **5/5**。这些结果不涵盖物理机器、生产 Secure Boot 信任链或 Windows 启动。

## ESP 配置

应用只从自己 `LoadedImage.DeviceHandle` 的文件系统打开 `\EFI\CloudOS\layerboot.cfg`。示例：

```text
protocol=1
volume=12345678-9abc-def0-1234-56789abcdef0
dir=\images\lab_1
image=active.qcow2
```

- 严格四行且顺序固定，末行也要有 LF；无 CR、BOM、NUL、空格或多余内容。`volume` 是非零 GPT **分区唯一 GUID**，十六进制大小写均可；不是磁盘 GUID 或文件系统 UUID。
- `dir` 含起始 `\` 共 2–255 字节，每个组件 1–255 字节。必须恰好一个起始 `\`，不能是根目录、含空组件或以 `\` 结尾。活动镜像和每个父名均为 1–255 字节的 basename，不要求固定后缀。
- 路径组件只接受 `A-Za-z0-9_.-`，拒绝 `.`、`..` 和任何尾随点。所有父镜像都从同一个目录打开；活动镜像计入最多八层，按 ASCII 大小写折叠检测重复名和循环。
- 源卷必须由固件暴露为独立、本地 GPT 逻辑分区，提供 Block I/O、Disk I/O 和 `EFI_PARTITION_INFO_PROTOCOL`。只按完整设备路径末端 GPT `HD()` 节点匹配 PARTUUID；拒绝重复 GUID、启动应用所在卷、任何 ESP，以及无法验证 GPT 类型或分区 GUID 的卷。NTFS 不需要 Simple File System（SFS），应用也不安装源卷的文件系统协议。

## 读取、交接和边界

- qcow2 内容按偏移、按需读取。FAT12/16/32 源仍用固件的只读文件句柄核对并持有打开文件；连接虚盘前仅建立 FAT 簇索引，回调从源卷的 Disk I/O 读，以避免在固件 FAT 的虚盘文件读取过程中重入同一个 FAT 驱动。簇索引每个文件簇 4 字节，总计上限 **256 MiB**（不预分配）；FAT32 自身每文件最多 **4 GiB − 1 字节**，不是虚拟磁盘容量上限。NTFS 直接使用有界的分区相对 Disk I/O，读取超过 **4 GiB** 的普通文件不需要整文件内存。对未识别的非 FAT/NTFS 卷仍保留原 `SetPosition` / `Read` 路径，须有固件 SFS；未验证特定 ext4 驱动。识别为 NTFS 后若校验失败，不会回退到 SFS。
- 虚盘只发布只读、512 字节扇区的 Block I/O。应用只连接该控制器，只接受完整前缀匹配的直接 `HD()` 子分区。必须恰有一个子分区提供可读的 `\EFI\BOOT\BOOTX64.EFI`；加载前只读取这一个启动文件（上限 **64 MiB**，仅 x64 EFI 应用），再带上完整子分区设备路径交给固件 `LoadImage` / `StartImage`，由固件执行原有安全策略。不会尝试宿主启动文件，也不会更改 Secure Boot、BCD 或启动变量。源 qcow2 及承载它的文件系统在运行期间不得被其他组件修改。
- 子应用返回或失败后，应用显示阶段及 EFI 状态并返回调用者。清理先断开虚盘驱动、检查子设备、撤除协议，再关闭源卷文件并释放内存；若固件拒绝拆卸，保留独立驱动代码、上下文和仍需的资源，以便后续安全卸载。
- 这是 **Boot Services 阶段**的交接。另有[实验性 Windows 启动级存储驱动](../../windows/layerdisk/README.md)，但 `ExitBootServices` 后的 qcow2 访问、Windows 桌面和生产大镜像均需独立验收；EFI 探针通过不意味着这些场景通过。

## NTFS 只读子集

- 支持干净卸载的 NTFS 3.1；BPB 扇区大小必须与 Block I/O 一致，为 512–4096 字节的二次幂；簇不超过 64 KiB，`FILE`/`INDX` 记录为 512–4096 字节。支持 `$MFT` 在一个基记录内描述的碎片化 runs。不回放日志，不修复卷或使用 MFT 镜像兜底，不验证休眠会话是否仍占用卷。
- 路径逐级按 `$I30` 目录索引查找，支持驻留索引根及 `INDEX_ALLOCATION`/`BITMAP`；验证多扇区 fixup、目录关系、MFT 记录号和序列号。只选择完整 ASCII 长名（不解析 DOS 短别名），拒绝大小写或 `$UpCase` 折叠冲突、重解析点及多硬链接。非匹配的 Unicode 名可存在于同一目录。
- 活动及父镜像均须为普通文件、非驻留、完整初始化的未命名 `$DATA`，由一个基记录内的 runs 描述。拒绝稀疏、压缩、加密、驻留数据、命名数据流、`ATTRIBUTE_LIST` / 扩展记录和版本或布局超出子集的卷。
- 每个流最多 **256** 个 runs，每级目录的外部索引最多 **4096** 个块。NTFS 元数据和层链的 runs 以有界缓冲区驻留，固定内存不到 **100 KiB**；单次源读盘最多 **1 MiB**。镜像和卷必须在整个 Boot Services 使用期间保持不变。

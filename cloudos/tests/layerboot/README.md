# Layerboot 隔离验收

在 `cloudos/core` 模块目录设置 `GOWORK=off` 后运行下列命令。验收本身用 Go，不需要 `sh`、挂载文件系统、管理员权限或 Windows 镜像。只使用可信的工具和构建产物；不要传入现有 VM、系统盘、用户盘或物理盘路径。

## Go CLI 与真实 qcow2

```text
go test ./integration/layerboot -run TestLayerRuntime -count=1 -v
```

把可信的 `qemu-img`、`qemu-io` 加进 `PATH`；任一缺失时，测试会明确打印 `SKIP`。默认将本地 `cloudos-runtime` 编译到临时目录；也可用 `CLOUDOS_LAYERBOOT_RUNTIME` 指向已构建的可信 CLI。测试自建 `systems/demo/image.qcow2`（4 MiB），只调用带显式 `--systems-dir` 的分层命令。它检查 JSON 信封、同目录 L2→L1→L0 backing 链、三个角色在同一偏移的不同写入、非管理员发布被拒绝、发布与重置后的真实数据、旧版本仍可用，以及 L0 和旧 L1 的 SHA-256 不变。`qemu-io` 读取前先检查整条链的 basename 和普通 qcow2 头，不跟随链接、仓库外路径或 external-data 模式。

## UEFI / OVMF

从 `cloudos/firmware/uefi` 构建项目固件（编译器可用时运行 `make`），产物为 `cloudos/firmware/uefi/build/CloudOSLayer.efi`。再回到 `cloudos/core`，将可信的 `qemu-system-x86_64`、`qemu-img`、`qemu-io`、`clang`、`ld.lld` 加进 `PATH`，按环境设置变量：

| 变量 | 值 |
| --- | --- |
| `CLOUDOS_LAYERBOOT_UEFI` | `1`，明确启用实际启动 |
| `CLOUDOS_LAYERBOOT_STAGE` | `1`，用 CLI 准备 L2 并使用 `layer-stage` 生成的 EFI 和配置；省略时直接用 QEMU 创建链，不依赖 CLI |
| `CLOUDOS_LAYERBOOT_EFI` | 可信 `CloudOSLayer.efi` 路径；默认使用上述仓库构建产物 |
| `CLOUDOS_LAYERBOOT_OVMF_CODE` / `CLOUDOS_LAYERBOOT_OVMF_VARS` | 配套的非 Secure Boot OVMF；默认尝试 Debian 的 `/usr/share/OVMF/OVMF_CODE_4M.fd` 和 `OVMF_VARS_4M.fd` |
| `CLOUDOS_LAYERBOOT_QEMU_DATA` | 可移植 QEMU 所需的资源目录（即 `-L`；例如解包目录的 `share`），系统安装可省略 |
| `CLOUDOS_LAYERBOOT_ASSETS` | 运行 `go test -c` 生成的独立测试程序时，指向本目录的绝对路径；同时显式设置 EFI 产物及使用的 CLI 路径 |

```text
go test ./integration/layerboot -run TestLayerBootUEFI -count=1 -v
```

本机实测组合：Windows QEMU **10.2.0**、Debian OVMF **2025.02-8+deb13u1**、Clang/LLD **21.1.6**。此组合通过 `CLOUDOS_LAYERBOOT_STAGE=1` 路径。缺少工具或默认固件文件时会打印 `SKIP`；不可用的显式文件、编译失败或 60 秒超时均算失败。无串口、无成功标志不是通过。Windows QEMU 11.0.50 的无串口超时没有在这里归因；可先用上述版本和配套 OVMF 复现对照。

探针只向 QEMU 提供一个新建、只读的 `outer.qcow2` 和临时 OVMF CODE/VARS 副本，使用 TCG、`-nodefaults` 和 `-nic none`。磁盘的 ESP 有测试启动器、`CloudOSLayer.efi` 和 `\EFI\CloudOS\layerboot.cfg`；另一个 GPT FAT16 分区存放层链文件。配置恰为 `protocol=1`、`volume=<GPT 分区唯一 GUID>`、`dir=\TCI\DEMO`、`image=<活动文件 basename>` 四行。内层 EFI 不直接暴露给 QEMU；它必须从 loader 安装的只读虚拟分区启动，读出分别位于 L0/L1/L2 的三个随机标记，并确认写入返回 `EFI_WRITE_PROTECTED`，才会向串口写出唯一的 `CLOUDOS_LAYERBOOT_OK:<nonce>`，同时让 QEMU 返回 33。

| 负向场景 | 必须观测到（且不能有成功标志） |
| --- | --- |
| GPT GUID 不存在 | loader `EFI_NOT_FOUND`（`0x800000000000000e`） |
| 把启动 ESP 当作数据卷 | loader `EFI_ACCESS_DENIED`（`0x800000000000000f`） |
| 镜像 basename 不存在 | loader `EFI_NOT_FOUND` |
| 选到存在的另一角色 L2 | 探针读取到 L0/L1，但缺少 L2 标记：`CLOUDOS_LAYERBOOT_PROBE_FAIL:top`，并返回 `EFI_COMPROMISED_DATA`（`0x8000000000000021`） |

所有负向场景还要求测试启动器观测到真实 EFI 错误且 QEMU 返回 35。测试不操作宿主 BCD、实体磁盘、已有 VM 或 NVRAM。通过只证明 UEFI Boot Services 阶段的链载和只读访问，**不证明** `ExitBootServices` 之后的存储驱动接管、Windows 或裸机启动。

## 真实 NTFS 大文件验收

使用同样的 QEMU、Clang 和 OVMF 路径，设置 `CLOUDOS_LAYERBOOT_NTFS=1`，在 `cloudos/core` 运行 `go test ./integration/layerboot -run '^TestLayerBootNTFS$' -count=1 -v`。显式启用时，缺乏工具/测试文件算失败而非跳过。数据分区由 `mkntfs` 和 `libntfs-3g` 创建，不向固件提供 NTFS Simple File System。6 GiB 测试卷的元数据、extent 清单和少量已分配块保存在 `ntfs/template.bin.gz`；可在 Linux 用 `ntfs/make-template.sh` 重建。模板不含 Windows 或厂商程序。

探针在三层 qcow2 链上检查随机数据，并要求同一次启动的 ACPI SSDT、启动 ESP/数据卷选择表 `CLHB`、只读语义都正确。L2 的标记实际位于 qcow2 文件偏移 **4,311,745,024**；截断到 32 位或只把文件标为大文件都不能过关。不存在的卷、以启动 ESP 作数据卷、带 NTFS 稀疏属性的文件必须被拒绝，外层可丢弃镜像必须保持哈希不变。Windows 宿主使用普通临时稀疏文件和二进制随机写构造介质，且在启动前从最终 qcow2 读回整个 ESP；不使用 `qemu-io -s` 复制二进制固件（某些 Windows 构建将该输入当文本）。

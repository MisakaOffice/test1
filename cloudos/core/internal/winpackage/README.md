# CloudOSLayerDisk 驱动包资格检查

## Go 调用契约

`Inspect(ctx context.Context, root string) (Report, error)` 只读取包，不安装或加载驱动，不修改目标镜像、注册表或启动项。目录必须恰好包含 `CloudOSLayerDisk.inf`、`CloudOSLayerDisk.sys`、`CloudOSLayerDisk.cat` 三个普通非空文件，按此顺序输出。目录或文件的符号链接、Windows 重解析点以及文件硬链接均被拒绝。INF、SYS、CAT 的大小上限分别为 1、64、16 MiB。

`Report.Status` 的 Go 类型是 `Status`（定义为 `type Status string`），JSON 字段为 `status`。`Report.Files` 的实际类型是 `[]FileReport`，JSON 字段为 `files`。`FileReport.Name string`（`name`）是固定的文件名，`FileReport.SHA256 string`（`sha256`）是完整原始文件的 SHA-256，以 64 个小写十六进制字符表示。已安全读完的文件才有记录；失败时清单可能不完整，也不代表其中的文件已通过验证。哈希包含 BOM 和换行等原始字节，不是 Authenticode 哈希。

| `Status` 常量 | 字符串值 | 含义 |
| --- | --- | --- |
| `StatusMissing` | `missing` | 包目录或必需文件不存在 |
| `StatusInvalid` | `invalid` | 布局、INF、PE 不合格，或验签后包内容已变化 |
| `StatusSignatureUnavailable` | `signature_unavailable` | 结构有效，但无可用的可信 Windows 验签能力 |
| `StatusSignatureRejected` | `signature_rejected` | 结构有效，但 CAT 生产发布者检查或内核策略验签未通过 |
| `StatusSignatureVerified` | `signature_verified` | 结构与签名均通过 |
| `StatusInspectionError` | `inspection_error` | 权限、I/O、暂存或上下文错误，同时返回非 `nil` 的 `error` |

其他状态正常返回 `nil` 错误，`Report.Reason`（`reason`）只用于诊断，不用于机器判定。调用方仅在 `err == nil && report.SignatureVerified` 时接受；还可核对 `report.Status == winpackage.StatusSignatureVerified` 和 `report.StructureValid`。WinPE 调用方应对它实际要使用的固定三文件重新计算并比对完整清单，最好在调用方独占的不可变目录中使用该副本。报告绑定的是已检查的字节，不锁住返回之后的源路径，也不能作为独立的签名证明。

## 检查范围

- **结构：** SYS 必须是带 DOS/PE 头、有效节数据和有文件内容支撑的可执行入口的 AMD64 Native PE32+。CAT 在结构阶段只保证非空、普通文件并可读；不把 CAT 后缀当作签名。
- **INF：** 检查 `[Version]` 的 Windows NT 签名声明、存储设备类及 CAT 引用；沿 `[Manufacturer]` 的 `NTamd64`（可带版本限定）型号和实际 `DDInstall` 节解析主硬件 ID `ACPI\CLOS0001`。关联服务必须是 `CloudOSLayerDisk`，并声明 `ServiceType=1`、`StartType=0`、固定 SYS、匹配的复制目标及服务级 `HKR,Parameters,HandoffPartition` 的 `REG_SZ`。该值可以是空占位；目标分区是否存在、值是否符合目标机配置不由该包判定。支持 UTF-8（可带 BOM）及带 BOM 的 UTF-16LE/BE，包括中文描述；建议发布时使用带 BOM 的 UTF-16LE 以避免目标系统代码页差异。不接受 ANSI 本地代码页、改变结构含义的本地化字符串、外部 `Include`/`Needs` 或不明确的安装链。不是完整 SetupAPI 或 InfVerif，不能证明目标 Windows 会选择并安装此 INF。
- **Windows 内核策略：** 仅从本机 HKLM 注册的标准 `Program Files` / `Program Files (x86)` 下的 `Windows Kits\10\bin\10.0.<build>.<revision>\{x64,arm64}\signtool.exe` 选择工具。不从 `PATH`、包、环境变量或 CLI 接收可执行路径。要求本地无链接路径、Microsoft 生产根签名和原始 `SignTool.exe` 文件名；不接受任意重命名的 Microsoft 可执行文件。将已哈希的字节复制到具有持久 ACL 的本地受限临时目录，固定 CAT 路径，确认 CAT 的微软硬件兼容性发布者及生产根后，对 INF、SYS 分别使用 `verify /kp /c`。两次均须返回 0；警告、无签名、缺工具、信任链缺失、非生产签名均不能放行。验证后重新比对源清单，避免在返回前关联到不同的文件。SDK 目录、Windows 信任组件和操作系统本身必须由可信管理员维护。
- **WinPE 与 Linux：** 精简 WinPE 可能没有合适的 SDK、信任组件或可用暂存卷，会阻断。Windows 生产验证依赖该环境的策略、证书及撤销信息；若要求全程断网，应在预先配置好所需信任数据的隔离 Windows 环境运行，不能把离线缺失的证书或撤销信息当成验证通过。Linux 只做结构和原始 SHA-256，`SignatureVerified` 恒为 `false`。将同一组字节交给受控 Windows 环境运行 `Inspect`，并通过可信通道核对三项哈希；Linux 上通用的 PKCS#7 验证、JSON 布尔值、打包印章或仅比较哈希都不能替代 Windows 内核策略验签。
- **实机：** 通过不表示通过 WHQL/HLK，也不证明任一目标 Windows 镜像的代码完整性策略会接受、更不证明存储驱动能启动或正确访问分层磁盘。仍需正式 Microsoft 生产签名和适用的系统、硬件、Secure Boot、代码完整性及启动测试；自签不能替代。

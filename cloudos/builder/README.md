# CloudOS 介质构建

标准目标是 Debian Bookworm amd64 Live ISO。构建机需安装 Debian `live-build`、`rsync`、与 `cloudos/core/go.mod` 兼容的 Go 1.26 工具链，以及项目所需的 Node.js/npm。在专用、可信的 Debian 构建环境中，从仓库根目录执行：

```bash
(cd cloudos-client && npm ci && npm run build)
sudo bash cloudos/builder/build-live-iso.sh
```

Live 还需要 Linux 版 Electron（`cloudos-client/node_modules/electron/dist/electron`）。构建账户需能访问上述工具、网络镜像站和项目文件。在 Windows 上运行 `cloudos/builder/build-cloudos-staging.ps1` 只生成叠加文件归档，不是可启动 ISO，也不替代 Linux Electron 或完整的只读安装源。

Live 和 staging 共用以下输入：

- 构建账户的 `PATH` 需有 Zig 0.15.2 和 Python 3.11+（Debian `python3`，Windows `python`）。两端均从 `cloudos/firmware/fastboot/factory.zig` 和 `cloudos/firmware/uefi/` 的 NTFS 源码构建 x64 未签名应用，不接受预制 EFI。校验 PE、入口和工厂协议后，将 `/usr/local/libexec/cloudos-factory.efi` 及 `.sha256`（小写十六进制和 LF）放入根文件系统，同一摘要通过 Go `-X clouddesktop/cloudos/core/internal/factorynative.factoryEFIHash=…` 注入。Live hook 回读核对。旁文件供核对，不是签名或信任锚。
- 介质仍用 Debian 签名引导链；构建器不写 ESP、不更改 Secure Boot 或启动顺序。仅在已明确关闭 Secure Boot 的受控终端，由运行时验证并按需部署独立应用。构建失败不能改用 QA 或旧 EFI。
- `cloudos/core/` 和仓库根目录的 `shared/`：以 `GOWORK=off` 编译 Linux 和 Windows amd64 工具；保留核心 `internal/disklayout`、`cmd/cloudos-vhdxprep` 下的 `README.md`。核心和 Guestool 的本地 `replace` 均只指向 `clouddesktop/shared`，不指向彼此。
- `cloudos-client/package.json` 及本轮完整 `out/`（入口为 `main/index.js`、`preload/index.js` 和 `renderer/index.html`，包含渲染资源）。终端仍使用 `/opt/tci/cloudos/admin-client` 和 `CLOUDOS_UI_MODE=boot-selector`。
- `cloudos/boot/native-vhdx.example.json`、`cloudos/systemd/`。`/etc/tci` 由构建器创建，不依赖代理配置。
- 操作手册 `cloudos-single-ssd-pilot.md` 与 `cloudos-lan-guide.zh-CN.md` 不随仓库保存；构建器会从环境变量 `CLOUDOS_DOCS_DIR` 指向的仓库外目录（默认 `<仓库>/docs`，未设置 `CLOUDOS_DOCS_DIR` 时）读取并打包，文件不存在则跳过，不会导致构建失败。要随介质附带可执行：本机 `CLOUDOS_DOCS_DIR=E:/CloudOS-docs`。

## 通用安装的 Windows 独立引导

仅在允许使用相应 Windows 文件的本地构建中，同时提供三个环境变量：`CLOUDOS_INSTANCE_MANAGER` 为已核验的微软 `bootmgfw.efi` 绝对路径，`CLOUDOS_INSTANCE_MANAGER_SHA256` 为可信来源预先确认的文件摘要，`CLOUDOS_INSTANCE_BCD` 为已批准的冷启动 BCD 绝对路径（固定 SHA-256 `4cc64731c910d11f74173f35674fe68b9b51df4e3f94e917353eb8521762af0b`）。Windows 构建另验 Authenticode；Linux 构建只检查证书表结构和固定摘要，操作者需事先核验微软签名。不要将二进制资产提交到源码库或公开分发未经授权的介质。

安装介质内两文件位于 `/etc/tci/instance-boot/`，属主 root，文件权限 `0600`。从 Windows staging 转装时必须恢复这些权限，不能将二进制文件按文本转换换行。运行时按摘要核对后，以本机 GPT 和实例 ID 创建独立引导，导入后从编辑菜单部署。未提供三项时保留仅存储路径；旧的仅存储实例需用原包重新导入，不自动修改原件。

## Windows 个人盘服务输入

两个构建器默认随附 `cloudos-datamount.exe` 和 `datamount.md`，不自动安装服务。按构建环境选择一种来源：

- **源码**：保留 `guestool/` 和 `shared/`，从 `guestool/cmd/cloudos-datamount` 构建程序并取该目录的 `README.md` 作为说明。
- **预制目录**：将 `CLOUDOS_WINDOWS_HELPERS` 指向直接包含 `cloudos-datamount.exe`、`datamount.md` 和 `SHA256SUMS` 的可信目录。此时可不放 `guestool/` 源码，核心构建仍需要 `shared/`。例如 Debian 用 `sudo env CLOUDOS_WINDOWS_HELPERS=/srv/windows-helpers bash cloudos/builder/build-live-iso.sh`；Windows 在执行 staging 脚本前设置 `$env:CLOUDOS_WINDOWS_HELPERS = 'D:\windows-helpers'`。`stage-datamount.go` 检查两个文件的摘要、程序入口及目标平台，不验证发布者签名。显式指定目录后校验失败会终止构建，不回退到源码。

可在有 Guestool 源码的仓库根目录运行 `go -C guestool run ./cmd/build-windows-helpers -out <全新目录>` 制作预制目录。按 `SHA256SUMS` 核对文件；介质只取上述两项，不整包复制。`cloudos-guest-repair.exe`、`repair.md` 和仅用于修复服务的 `install.ps1` 另行交付。两个 Windows 本地服务均不是管理代理，介质不附带代理或管理凭据。

## 构建检查

从仓库根目录运行 `pwsh -File cloudos/tests/cloudos-contract.ps1`、`pwsh -File cloudos/tests/native-packaging.ps1` 和 `python -B -m unittest discover -s cloudos/builder/gui-native-media -p test_package.py` 检查构建契约，不生成 ISO。

- `config/` 存放 Live 配置；`cloudos/systemd/` 是单元文件的唯一来源。Live 构建每次在 `cloudos/build/live-build/config/includes.chroot/` 重建载荷，只从源模板取明确需要的策略文件，旧的脚本、工具和二进制缓存不会混入镜像。
- 标准构建使用 Debian 签名 shim/GRUB、Go 安装器和运行时，随附 `cloudos-vhdxprep.exe` 和 `cloudos-datamount.exe`。不构建或复制实验 `CloudOSLayer.efi`、`cloudos-driverprep.exe`，无需为此安装 Clang/LLD。实验的独立过程见[固件开发说明](../firmware/uefi/README.md)。
- GUI 使用非 root 的 `tci` 账户。保留 `live-config.noroot` 和 `live-config.nottyautologin`；不要分发终端凭据、磁盘登记信息、Windows 或 WinPE。
- Live 镜像随附 `cloudos-lan-provision`，在 `/usr/local/sbin` 中必须为 `root:root 0700`；Windows staging 归档不作为 Unix 权限来源。首装仍须在目标机绑定本机磁盘和可信 Windows 引导资产，通用介质不预置任何机器的策略。参见局域网同传指南（仓库外文档 `cloudos-lan-guide.zh-CN.md`）。
- ISO 输出为 `cloudos/output/cloudos-live-amd64.iso`。发布前回读校验和并在独占测试台验证默认冷启动、GUI 点击与文本终端；不要把构建成功当作 Windows 已启动。见试点指南（`cloudos-single-ssd-pilot.md`）和介质验收记录（`cloudos-single-ssd-pilot-validation.md`，均在仓库外文档目录）。
- 构建钩子调用 `cloudos-install check-source --source-root /`，共用安装器的目录权限、内核、initramfs、Debian 包与签名检查，不读取目标盘或更改 UEFI。重打包现有 ISO 时也应在最终 SquashFS 的只读挂载点执行同一检查；此步骤不代替拔 ISO 冷启动。

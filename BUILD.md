# OpenTCI 编译文档

> **状态：待完善（Work in Progress）**
> 本文档按当前仓库脚本与模块配置整理，部分场景（交叉编译全链路、Secure Boot 签名验收、工厂镜像验收）仍需结合实机补充。

## 1. 命名与模块约定

项目对外名称为 **OpenTCI（opentci）**，当前代码仍处于由旧代号 `CloudOS` 演进的过程中，编译时会看到以下名称并存（均属正常，不要混改）：

- 仓库目录：`manager/`（原 `cluster/`）。
- Go module 路径：仍使用 `clouddesktop/...` 前缀，例如 `clouddesktop/cluster`（目录为 `manager/`）、`clouddesktop/cluster/desktop`（目录为 `manager/desktop`）、`clouddesktop/cloudos/core`（目录为 `cloudos/core`）。
- 二进制与打包产品名：服务端/管理端叫 `cluster-server`、`clusterctl`、`cluster-desktop`，打包产品键叫 `cluster`；终端代理产品键叫 `guestool`。

所有 Go 模块构建都需设置 **`GOWORK=off`**（仓库不使用 `go.work`，模块间通过各 `go.mod` 的 `replace` 相对路径互相引用）。

## 2. 工具链要求

| 工具 | 版本 / 用途 | 说明 |
| --- | --- | --- |
| Go | 核心模块 `go 1.26` / `1.26.0`；桌面模块（`manager/desktop`、`guestool/desktop`、`desktop-ui`）要求 `go 1.27.3` | `packaging/build.py` 中固定 `GOTOOLCHAIN=go1.27.3`。建议安装 Go 1.27.3 或开启工具链自动下载；本机若只有 Go 1.26.3，桌面模块与统一打包会失败 |
| Python | Python 3（3.12/3.13 可用） | 仅依赖标准库；建议统一加 `-B` 运行，避免生成 `__pycache__` |
| Zig | Zig 0.15.x（项目使用 0.15.2 系列），需在 `PATH` 中 | 构建工厂 EFI / 默认启动 EFI 时由 `package.py` 自动调用 `zig build-exe ... -target x86_64-uefi` |
| Node.js / npm | Node 22（Electron 33、electron-vite 3、Vite 6） | `cloudos-client/` 前端构建 |
| NSIS 3 | 仅打 Windows 安装包需要 `makensis` | `packaging/build.py` 依次查找 `MAKENSIS` 环境变量、`PATH`、以及 `%LOCALAPPDATA%\electron-builder\Cache\nsis\nsis-3.0.4.1\makensis.exe` |
| Debian live-build | Debian bookworm 环境、`lb` 命令、root 权限 | 仅构建 CloudOS Live ISO 需要（原生 Debian 或 Debian 虚拟机均可） |

## 3. 快速验证与合同测试

在提交或打包前建议运行（PowerShell 环境）：

```powershell
# 打包与运行时合同测试（不需要额外硬件）
.\cloudos\tests\native-packaging.ps1
.\cloudos\tests\cloudos-contract.ps1

# 打包脚本单元测试（Python）
python -B -m unittest discover -s packaging -v
```

说明：`python -B -m unittest ...` 共 8 项，其中 `test_ipxe_verified_payload` 在未预热 iPXE 缓存时自动跳过；先运行一次 `python -B packaging/ipxe.py` 下载并校验缓存后即可完整执行。

## 4. 分组件编译

### 4.1 共享库 `shared/` 与核心后端 `cloudos/core`

`shared/` 不产出可执行文件，测试方式：

```bash
cd shared && GOWORK=off go test ./...
```

`cloudos/core`（`module clouddesktop/cloudos/core`）包含 `cloudos-runtime`、`cloudos-fleet`、`cloudos-install`、`cloudos-lan-provision`、`cloudos-vhdxprep` 等工具：

```bash
cd cloudos/core
GOWORK=off go build -o bin/ ./cmd/cloudos-runtime ./cmd/cloudos-fleet ./cmd/cloudos-lan-provision
GOWORK=off go test ./...
# 交叉编译 Windows 侧 VHDX 维护工具
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOWORK=off go build -o cloudos-vhdxprep.exe ./cmd/cloudos-vhdxprep
```

### 4.2 管理服务与桌面管理端 `manager/`

注意：源码目录是 `manager/`，但 module 名仍是 `clouddesktop/cluster`。

```bash
# 服务端与命令行（在 manager/ 目录执行）
cd manager
GOWORK=off go build -trimpath -o bin/cluster-server ./cmd/cluster-server
GOWORK=off go build -trimpath -o bin/clusterctl ./cmd/clusterctl
GOWORK=off go test ./...

# 原生桌面管理端（在 manager/desktop/ 目录执行，需 Go 1.27.3）
cd desktop
GOWORK=off go build -tags mygo_nowebview -trimpath -o cluster-desktop .   # Windows 可加 -ldflags="-H=windowsgui"
GOWORK=off go test -tags mygo_nowebview ./...
```

### 4.3 终端代理 `guestool/`

```bash
cd guestool

# Windows 代理、控制端与模拟器
GOWORK=off go build -o bin/guestool-windows.exe ./cmd/guestool-windows
GOWORK=off go build -o bin/guestoolctl.exe ./cmd/guestoolctl

# Linux 代理（交叉编译示例）
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 GOWORK=off go build -o bin/guestool-linux ./cmd/guestool-linux

# 原生桌面客户端（需 Go 1.27.3，目录 guestool/desktop）
cd desktop && GOWORK=off go build -tags mygo_nowebview -o guestool-desktop .

# 打包离线修复/挂载辅助工具目录（在 guestool/ 目录执行）
cd .. && GOWORK=off go run ./cmd/build-windows-helpers -out /tmp/cloudos-helpers-new
```

`build-windows-helpers` 注意事项：

- `-out` 指定的目录**必须尚不存在**；成功后生成同名目录（不是 zip），含 `cloudos-guest-repair.exe`、`cloudos-datamount.exe`、`install.ps1`、`repair.md`、`datamount.md` 和 `SHA256SUMS`。
- 编译时强制 `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off`（纯离线、不自动下载工具链或依赖），因此本机须已装好匹配 Go 版本且模块缓存已预热。

已知测试环境差异：在 Windows 管理员提升令牌下运行 `guestool` 全量 `go test ./...` 时，`internal/agent` 的 8 个 `TestExternal*` 与 `internal/localipc` 的 `TestPipeAccess` 可能因新建文件 Owner 为当前用户 SID（而非 Administrators）而失败，与编译本身无关。

### 4.4 前端桌面客户端 `cloudos-client/`（Electron + Vue）

```bash
cd cloudos-client
npm install          # 若在 Linux 上构建 Live ISO，必须在 Linux 上执行以取得 Linux 版 Electron 运行时
npm run build        # vue-tsc --noEmit && electron-vite build，产出 out/main、out/preload、out/renderer
npm test             # vitest
npm run pack         # 可选：electron-builder --dir，输出到 release/
```

构建产物目录 `out/` 是 Live ISO 和 staging 打包的**强制前置输入**，缺失时构建脚本会直接报错退出。

### 4.5 统一打包（deb + Windows NSIS 安装包）

入口脚本：`packaging/build.py`。

```bash
# 可选预热 iPXE 下载与哈希校验缓存（缓存在 .tmp/ipxe/，首次需联网访问 deb.debian.org）
python -B packaging/ipxe.py

# 全部目标（linux deb + windows NSIS），需 makensis
python -B packaging/build.py --version 1.0.0 --target all

# 仅 Linux deb（不需要 NSIS）
python -B packaging/build.py --version 1.0.0 --target linux

# 仅 Windows NSIS
python -B packaging/build.py --version 1.0.0 --target windows
```

内部行为与产物：

- 脚本内交叉编译固定 `CGO_ENABLED=0`、`GOWORK=off`、`GOTOOLCHAIN="go1.27.3"`；产品键 `cluster` 映射到源码目录 `manager/` 与 `manager/desktop/`，产品键 `guestool` 映射到 `guestool/` 与 `guestool/desktop/`。
- 输出目录为仓库下 `.tmp/cluster-dist/`（中间临时目录自动清理）：
  - Linux deb（版本号示例为 `1.0.0`）：
    - `cloudos-cluster-server_1.0.0_amd64.deb`（服务端，含 systemd unit `cloudos-cluster-server.service`）
    - `cloudos-cluster-desktop_1.0.0_amd64.deb`（桌面端，含 netboot iPXE 资产与文档）
    - `cloudos-guestool-service_1.0.0_amd64.deb`（终端代理服务）
    - `cloudos-guestool-desktop_1.0.0_amd64.deb`（终端托盘桌面端，依赖同版本 service 包）
  - Windows 安装包：
    - `cloudos-cluster-1.0.0-windows-amd64-setup.exe`
    - `cloudos-guestool-1.0.0-windows-amd64-setup.exe`
  - 校验文件：`SHA256SUMS`（`--target all/windows`）或 `SHA256SUMS.linux`（`--target linux`）。
- 首次联网拉取 iPXE 后会做固定 SHA-256 校验；完全离线环境需先在有网机器执行一次 `python -B packaging/ipxe.py` 并把 `.tmp/ipxe/` 一并带上。

### 4.6 CloudOS Live ISO（完整可启动镜像）

**构建环境**：Debian bookworm x86_64、已安装 `live-build`、root 权限、`zig` 在 `PATH`、Go 工具链可用，并且已在 **Linux** 上对 `cloudos-client` 执行过 `npm install` 和 `npm run build`。

```bash
sudo bash cloudos/builder/build-live-iso.sh
```

产物与目录：

- 输出 ISO：`cloudos/output/cloudos-live-amd64.iso`
- 中间构建目录：`cloudos/build/live-build/`（每次构建前若已有 `config` 会执行 `lb clean --purge`）
- 包内布局（脚本自动完成）：
  - `usr/local/libexec/`：交叉编译的 9 个 Linux Go 核心程序（带 factory EFI / 版本 ldflags 注入）。
  - `usr/local/sbin/cloudos-lan-provision`：权限 `0700`。
  - `usr/local/share/cloudos/windows/`：`cloudos-vhdxprep.exe`（Windows amd64）和 `cloudos-datamount.exe`。
  - `usr/local/share/doc/cloudos/`：4 个随包手册（`single-ssd-pilot.md`、`cloudos-lan-guide.zh-CN.md`、`installer.md`、`winpe.md`，来自 `cloudos/manuals/`）。
  - `opt/tci/cloudos/admin-client/`：`cloudos-client` 的 `out/` 与 `package.json`；Electron 运行时复制到 `/usr/lib/cloudos-electron/` 并软链 `/usr/bin/electron`。
  - `etc/systemd/system/`：4 个 CloudOS 单元（`cloudos-boot-menu`、`cloudos-gui`、`cloudos-gui-session`、`cloudos-fleet`）。

可选环境变量：

| 变量 | 作用 |
| --- | --- |
| `CLOUDOS_WINDOWS_HELPERS` | 指向预构建的 Windows helpers 目录（跳过源码构建 `cloudos-datamount.exe`，须通过绝对路径提供） |
| `CLOUDOS_INSTANCE_MANAGER` / `CLOUDOS_INSTANCE_BCD` / `CLOUDOS_INSTANCE_MANAGER_SHA256` | 额外打入实例引导管理器；三者必须同时设置或都不设 |
| `LB_MIRROR_BOOTSTRAP` / `LB_MIRROR_CHROOT` / `LB_MIRROR_BINARY` / `LB_MIRROR_SECURITY` / `LB_ARCHIVE_AREAS` | 自定义 Debian 镜像源与组件（默认使用清华镜像与官方 security 源） |

### 4.7 Staging 归档（Windows PowerShell 可直接生成）

`cloudos/builder/build-cloudos-staging.ps1` 可在 Windows 上交叉编译 Linux 核心二进制并打 staging 包：

```powershell
.\cloudos\builder\build-cloudos-staging.ps1
# 或指定候选子目录名（只允许小写字母/数字/连字符，且目录不得已存在）
.\cloudos\builder\build-cloudos-staging.ps1 -Candidate pilot-01
```

- 前置条件：`cloudos-client/out/` 已构建；`zig` 在 `PATH`；PowerShell、Go、`python`、`tar.exe` 可用。
- 输出：
  - 默认：`cloudos/output/cloudos-staging-amd64.tar.gz`、`cloudos-staging-amd64.tar.gz.sha256` 以及同名解压目录。
  - 指定 `-Candidate pilot-01` 时输出位于 `cloudos/output/pilot-01/` 下。
  - 归档内包含 `rootfs/` 与 `manifest/`（`SHA256SUMS` 全量哈希清单、`build.json` 元数据）。
  - 注意 `manifest/build.json` 标记 `"iso_build_required": true`：staging 是叠加/分发归档，**不是直接可启动的 ISO**，最终启动镜像仍需走 Live ISO 构建链路（具体合并流程待补充）。
- 同理支持 `CLOUDOS_INSTANCE_MANAGER` 等三个环境变量（在 Windows 下还会额外校验管理器带有效 Microsoft Authenticode 签名）。

## 5. 随包手册清单（代码区保留的唯一 Markdown 文档集）

- `cloudos/manuals/`：`single-ssd-pilot.md`、`cloudos-lan-guide.zh-CN.md`、`installer.md`、`winpe.md`、`layerdisk.md`
- `guestool/manuals/`：`repair.md`、`datamount.md`

不要随意移动这些文件位置：ISO、staging、`stage-datamount.go`、`build-windows-helpers` 和驱动打包脚本均直接读取上述路径。其他设计文档与历史 README 归档在代码区之外（当前本地位于 `E:\CloudOS-docs`）。

## 6. 持续集成（CI）

仓库使用 GitHub Actions，配置见 `.github/workflows/ci.yml`，在推送到 `main`、向 `main` 提 PR 以及手动触发时运行，包含 4 个并行任务：

| 任务 | 运行环境 | 检查内容 |
| --- | --- | --- |
| `go` | ubuntu-latest + Go 1.27.x | `gofmt -l` 格式检查；7 个 Go 模块逐个执行 `GOWORK=off go vet` 与 `go test`（桌面模块带 `-tags mygo_nowebview`） |
| `cloudos-client` | ubuntu-latest + Node 22 | `npm ci`、`npm run typecheck`、`npm test`（Vitest）、`npm run build` |
| `packaging` | ubuntu-latest + Python 3.12 | `python -B -m unittest discover -s packaging -v` |
| `contracts` | windows-latest + Go 1.27.x | PowerShell 合同测试：`cloudos/tests/native-packaging.ps1`、`cloudos/tests/cloudos-contract.ps1` |

本地提交前可按第 3 节与各组件说明在本地跑通同样的检查；CI 依赖 `.github/workflows/ci.yml` 中声明的工具链版本（Go `1.27.x`、Node 22、Python 3.12）。

## 7. 常见问题

1. **`GOWORK` 报错或找不到本地 replace 模块**：确认在对应模块目录执行且已设置 `GOWORK=off`，不要自行新增 `go.work` 提交进仓库。
2. **桌面模块提示需要 go1.27.3**：当前本机 Go 为 1.26.3 时，`go` 会自动尝试下载 1.27.3 工具链；离线机器请预先安装 1.27.3。
3. **找不到 `zig` 或 EFI 构建失败**：Live ISO 与 staging 脚本都会调用 `gui-native-media/package.py` 编译 Zig UEFI 程序，需保证 `zig` 已加入 `PATH`。
4. **Windows 下 `makensis` 未找到**：设置 `MAKENSIS` 指向 `makensis.exe` 全路径，或先装 electron-builder 的 NSIS 缓存。
5. **实验性驱动目录**：`cloudos/windows/layerdisk/` 属于实验代码，其脚本引用了当前未跟踪的源文件，不纳入标准构建链路。

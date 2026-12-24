# AGENTS.md — OpenTCI 开发规范（面向 AI 编码智能体与贡献者）

> 本文件是本仓库的协作与开发约束。开始修改代码前请先通读；若与临时指令冲突，以用户当次明确要求为准，并在完成时说明偏离点。
> 项目名称：**OpenTCI（opentci）**，许可证：**GPLv3**（见 `LICENSE`）。

## 1. 仓库现状与命名约定

项目正在从旧代号 `CloudOS` / `CloudDesktop` 向 `OpenTCI` 过渡，以下并存命名**属于现状，不要批量“纠正”**：

- Go module 仍使用 `clouddesktop/...` 前缀（如 `clouddesktop/cluster`、`clouddesktop/cluster/desktop`、`clouddesktop/cloudos/core`、`clouddesktop/guestool`、`clouddesktop/desktop-ui`、`clouddesktop/shared`）。
- 源码目录 `manager/` 对应 module `clouddesktop/cluster`；`packaging/build.py` 中产品键 `cluster` 映射到源码目录 `manager/` 与 `manager/desktop/`，产品键 `guestool` 映射到 `guestool/` 与 `guestool/desktop/`。
- 二进制与打包名：`cluster-server`、`clusterctl`、`cluster-desktop`、`guestool-windows`、`guestool-linux`、`guestoolctl`、`guestool-desktop`；deb 包名为 `cloudos-<product>-<role>`；Windows 安装包为 `cloudos-<product>-<version>-windows-amd64-setup.exe`。
- systemd 单元、服务名、配置文件名（`cluster.json`、`agent.json`）、运行时默认数据目录（`CloudDesktop/cluster`）属于产品/部署标识，非必要不改；如确需更改须同步更新文档、脚本与测试。

## 2. 目录职责

| 路径 | 职责 |
| --- | --- |
| `cloudos/core/` | CloudOS 系统侧 Go 核心（`cloudos-runtime`、`cloudos-install`、`cloudos-fleet`、`cloudos-vhdxprep` 等） |
| `cloudos/builder/` | Live ISO 构建（`build-live-iso.sh`）、staging 打包（`build-cloudos-staging.ps1`）、EFI 打包（`gui-native-media/package.py`） |
| `cloudos/firmware/` | Zig/C UEFI 与 fastboot 源码（由 `package.py` 调 `zig build-exe` 构建） |
| `cloudos/manuals/`、`guestool/manuals/` | 随包手册（代码区唯一允许保留的成组 Markdown，见第 6 节） |
| `cloudos/tests/` | 合同测试（`*.ps1`）与 QA 脚本（`*.py`） |
| `manager/`、`manager/desktop/` | 管理服务（`cluster-server`/`clusterctl`）与原生桌面管理端（mygo GUI） |
| `guestool/`、`guestool/desktop/` | 终端代理、离线辅助工具与终端托盘桌面端 |
| `desktop-ui/` | 原生 Go 桌面程序共享 UI 库（主题、通用组件、远程协助封装） |
| `cloudos-client/` | Electron + Vue 3 + Ant Design Vue 4 的 CloudOS 本地界面（`electron/` 主进程与 preload，`src/` 渲染层，`tests/` Vitest 测试） |
| `packaging/` | Linux deb / Windows NSIS 安装包构建与 iPXE 资产校验 |
| `shared/` | 多模块共享库（`fleet`、`autojoin`、`discovery`、`vhdx` 等） |

## 3. Go 开发规范

### 3.1 模块与构建
- 仓库**没有** `go.work`，所有构建/测试命令必须带 `GOWORK=off`，不要提交 `go.work`。
- 工具链版本以各 `go.mod` 为准：`shared`、`cloudos/core`、`manager`、`guestool` 为 Go 1.26；`manager/desktop`、`guestool/desktop`、`desktop-ui` 为 Go 1.27.3。`packaging/build.py` 固定 `GOTOOLCHAIN=go1.27.3`。
- 跨模块依赖使用各 `go.mod` 中已有的相对路径 `replace`（如 `replace clouddesktop/shared => ../shared`），不要改为版本号或绝对路径。
- 修改后必须运行 `gofmt -w`，并至少执行对应模块的 `GOWORK=off go vet ./...` 与 `GOWORK=off go test ./...`。

### 3.2 代码风格与约定
- 遵循现有分文件组织（按领域拆 `about.go`、`view.go`、`session.go` 等），不要把所有逻辑堆进单一文件。
- 面向用户的界面文案、错误提示、日志说明使用中文，与现有代码保持一致；标识符、注释遵循 Go 惯例。
- 桌面端共享样式与组件优先复用 `clouddesktop/desktop-ui`（别名 `kit`），不要重复造主题色。
- 原生桌面弹窗遵循现有模式：
  - 使用 `ui.Modal(ctx.Key("..."), &app.open, func() { ... })`，配合 `dialogHeader` / `dialogCard` / `dialogFooter` / `dialogNotice`（见 `manager/desktop/dialog_ui.go`、`terminals.go`、`deploy.go`）。
  - 打开外部链接使用 `ctx.OpenURLThen(url, func(err error) { ... })`，**不要**在视图回调里调用 `mygo.Shell.OpenExternal`：后者经 `mygo.onMain` 阻塞主循环，在 `ui.Tester` 测试中会死锁。
  - 弹窗内的占位/未实现按钮只渲染不绑定副作用，不要用 TODO 假实现。
- 版本号注入：桌面/服务端可声明 `var version = "1.0.0"`，由 `packaging/build.py` 通过 `-ldflags "-X main.version=..."`（`cluster`）或 `-X clouddesktop/guestool/internal/inventory.Version=...`（`guestool`）覆盖；不要硬编码打包版本。
- 视图/交互逻辑优先写可测试的纯函数或 `ui.Tester` 测试：`ui.NewTester(app.view, 1280, 820)`，可断言 `HasText`、`OpenedURLs()`、`FailOpenURL()` 等；需要人工看效果时可仿照 `device_table_test.go` / `about_test.go`，通过环境变量输出 PNG（如 `MANAGER_ABOUT_PNG`）。
- 已知环境差异（非回归）：Windows 管理员提升令牌下运行 `guestool` 全量测试时，`internal/agent` 的 8 个 `TestExternal*` 与 `internal/localipc` 的 `TestPipeAccess` 可能因新建文件 Owner SID 与管道 ACL 失败，不要为此放宽安全校验。

## 4. CloudOS 客户端（Electron + Vue）规范

### 4.1 代码与界面
- 统一使用 Vue 3 `<script setup lang="ts">`、TypeScript 严格模式（`vue-tsc --noEmit` 必须通过）与 Ant Design Vue 4 组件。
- 模态框使用 `Modal as AModal` 导入与 `:open` / `@update:open`；弹窗组件由父级以 `v-if` 控制挂载（参考 `CloudOSBootApp.vue` 中 `<AboutDialog v-if="showAbout" ... />`），**不要**常驻渲染关闭态 Modal，否则残留的隐藏 DOM/按钮会污染现有测试选择器。
- 不要给常驻工具栏按钮随意添加 `data-action` 属性：现有忙碌态测试断言所有 `button[data-action]` 在锁定/执行中均被禁用；非锁定按钮请用独立 class（如 `about-entry-link`、`maintenance-storage-link`）。
- 状态、表单与校验沿用 `src/contracts/` 的类型与校验函数，避免在组件里手写重复解析。

### 4.2 Electron 安全边界（必须遵守）
- 窗口为 kiosk 模式（`contextIsolation: true`、`sandbox: true`、`nodeIntegration: false`），禁止外部导航与 `window.open`。
- 所有主进程 IPC 必须通过 `electron/main/index.ts` 的 `handle()` 包装（内部做 `hasTrustedRenderer` 校验），不要绕过注册裸 `ipcMain.handle`。
- `CLOUDOS_IPC_CHANNELS` 是固定白名单，`tests/cloudos-main-config.test.ts` 断言其完整数组；新增通道请单独定义常量并保持该数组不变，或同步更新测试。
- `contextBridge.exposeInMainWorld` 只允许暴露 `cloudos` 与 `cloudosMaintenance` 两个键；新增能力加到已有桥对象上并保持可选类型（`?`），避免破坏未提供该方法的既有测试桩。
- 任何外部链接打开必须先做严格 URL 白名单校验（参考 `src/contracts/about.ts` 的 `isDeveloperURL`），只允许固定常量 URL，禁止把渲染层传入的任意字符串交给 `shell.openExternal`。
- 渲染层不得直接访问 Node/Electron API，不引入远程内容或内联脚本。

### 4.3 测试与构建
- 测试位于 `cloudos-client/tests/*.test.ts`（Vitest + jsdom + `@vue/test-utils`），改动 UI 或 IPC 后运行：
  ```bash
  cd cloudos-client
  npm run typecheck
  npm test
  npm run build
  ```
- `npm run build` 会生成 `out/`（已被 `.gitignore` 忽略），是 Live ISO 与 staging 打包的强制前置输入；不要提交 `out/`、`node_modules/`、`release/`。

## 5. Python / PowerShell / 构建脚本规范

- `packaging/` 与测试脚本仅使用 Python 标准库；统一用 `python -B` 运行以避免生成 `__pycache__`。
- 不要修改 `packaging/ipxe.py` 中固定的 Debian iPXE 版本与 SHA-256 校验值；离线环境靠 `.tmp/ipxe/` 缓存，缓存缺失时脚本会自动联网校验下载。
- 打包输出统一落在 `.tmp/`、`cloudos/output/`、`cloudos/build/`（均已在 `.gitignore`），不得把产物提交进仓库。
- PowerShell 脚本使用 `$ErrorActionPreference = "Stop"` 与 `Copy-Required` 等既有辅助函数；修改打包路径时同步检查 `cloudos/tests/native-packaging.ps1` 与 `cloudos/tests/cloudos-contract.ps1` 中的文本断言并运行它们。
- 不要绕过或削弱系统安全策略；脚本中的确认流程（`--apply --confirm`、`--erase-existing`）不得为方便测试而默认开启。

## 6. 文档与随包手册规范

- 代码区允许保留的 Markdown 仅限：
  - 根目录：`README.md`、`BUILD.md`、`DEPLOY.md`、`AGENTS.md`；
  - 随包手册：`cloudos/manuals/`（`single-ssd-pilot.md`、`cloudos-lan-guide.zh-CN.md`、`installer.md`、`winpe.md`、`layerdisk.md`）与 `guestool/manuals/`（`repair.md`、`datamount.md`）。
- 其他设计文档、历史 README 归档在代码区之外（当前本机为 `E:\CloudOS-docs`），不要往仓库内新增零散 `.md` 或 README。
- **随包手册路径被脚本硬依赖**：`cloudos/builder/build-live-iso.sh`、`build-cloudos-staging.ps1`、`stage-datamount.go`、`guestool/cmd/build-windows-helpers/main.go`、`cloudos/windows/layerdisk/build.ps1` 直接读取上述路径，移动前必须全局搜索并同步修改与测试。
- 行为、构建方式、部署步骤或依赖变化时，同步更新 `README.md` / `BUILD.md` / `DEPLOY.md`；新增或变更开发约定时更新本文件。

## 7. 安全与数据红线

- **禁止提交任何密钥或凭据**：`cluster.json`、`agent.json`、`.env*`、证书私钥（`*.key`/`*.pfx`/`*.p12`）、API Token、真实服务器地址与账号信息。
- 不要在日志或回复中输出凭据（包括本机 Git credential helper 中的令牌）。
- 测试不得操作真实磁盘、真实虚拟机镜像或真实网络服务；`cloudos-install install --apply`、`--erase-existing`、`cloudos-vhdxprep` 写操作等仅可在文档中说明或显式受控环境执行。
- 不删除用户文件与外部文档目录（如 `E:\CloudOS-docs`）；不删除 `.workbuddy-ai/` 项目数据目录。
- 不要修改或提交与本任务无关的生成物、缓存或实验目录（如 `cloudos/windows/layerdisk/` 属实验代码，其脚本引用未跟踪源文件，不纳入标准构建链路）。

## 8. Git 规范

- 仓库身份（本地配置）：`user.name = JiuXia2025`、`user.email = 2025226181@qq.com`；远端 `origin = https://github.com/MatrixClass/OpenTCI.git`；默认分支 `main`，本地工作分支 `codex/tci-mvp` 跟踪 `origin/main`。
- 提交信息使用英文 Conventional Commits 前缀：`feat:`、`fix:`、`docs:`、`chore:`、`refactor:`、`test:`，正文说明改了什么与为什么；按模块/主题拆分提交，不要把无关改动混在一起。
- **严禁提交脏文件**（见下方 8.1 节）；提交前必须检查 `git status --short` 与 `git diff --cached --stat`，`gofmt` 与相关测试必须通过。
- 默认**不要**使用 `git push --force`、重写已推送历史或 `--no-verify`；确需变基/改写需先得到用户明确同意。
- 远端初始历史（`Initial commit`）已与本地通过普通合并保留，不要为了“线性历史”随意强推覆盖。
- `.gitignore` 已覆盖缓存、数据库、镜像/虚拟磁盘、Go/Zig/C 产物、Node/Electron 构建目录、Python 缓存、日志/配置密钥与 `.tmp/`；新增构建产物类型时同步补充忽略规则，不要用 `git add -f` 绕过。

### 8.1 不要提交脏文件（硬性要求）

“脏文件”指任何不属于本次有意修改的源码、测试或文档的本地文件。**禁止把脏文件提交进仓库或推送远端**，包括但不限于：

- 构建产物与中间目录：`.tmp/`、`cloudos/output/`、`cloudos/build/`、`cloudos-client/out/`、`dist/`、`dist-electron/`、`release/`、`bin/`、`zig-out/`、`.zig-cache/`、`*.o`、`*.obj`、`*.exe`、`*.dll`、`*.sys`、`*.test`、`coverage*.out`。
- 依赖与缓存：`node_modules/`、`__pycache__/`、`*.pyc`、`.pytest_cache/`、`.venv/`、`*.tsbuildinfo`、`.vite/`。
- 镜像、虚拟磁盘与大数据文件：`*.iso`、`*.img`、`*.qcow2`、`*.vhd`、`*.vhdx`、`*.vmdk`、`*.nvram`、`images/`、`*.db*`、`*.sqlite*`。
- 日志、本地配置与密钥：`*.log`、`.env*`、`cluster.json`、`agent.json`、`*.key`、`*.crt`、`*.pfx`、`*.p12`、含令牌/密码的脚本或记录。
- 工具/环境私有文件：`.vscode/`、`.idea/`、OS 缩略图/临时文件、`.workbuddy-ai/`、Codex/助手会话记录与临时截图、外部归档文档目录（如 `E:\CloudOS-docs`）。
- 与本次任务无关的本地改动、实验脚本、手工生成的空目录（Git 本身不跟踪空目录，也不要为占位添加 `.gitkeep` 之类的杂物）。

提交操作要求：

1. 禁止使用 `git add -A` / `git add .` / `git add --all` 盲加；**逐文件或逐目录显式暂存**本次改动。
2. 每次提交前运行 `git status --short` 与 `git diff --cached --stat` 核对清单；不确定是否该提交时先跑 `git check-ignore -v <路径>` 与 `git ls-files` 确认。
3. 不提交被 `.gitignore` 忽略的文件，禁止用 `git add -f` / `--force` 绕过忽略规则。
4. 提交/推送前确认工作区无遗漏的未跟踪脏文件；若误把脏文件加入暂存区，用 `git restore --staged <路径>` 撤回，已提交则从提交中移除并补齐 `.gitignore` 规则。
5. 推送前再执行一次 `git status --short` 与 `git log --stat -n <本次提交数>` 复核，确保远端不会出现脏文件。

## 9. 完成定义（DoD）

交付前逐项确认：

1. `gofmt` 完成；改动涉及的 Go 模块通过 `GOWORK=off go vet ./...` 与 `GOWORK=off go test ./...`。
2. 改动 `cloudos-client/` 时：`npm run typecheck`、`npm test`、`npm run build` 全部通过。
3. 改动 `packaging/` 时：`python -B -m unittest discover -s packaging` 通过（iPXE 缓存缺失时允许 1 项按设计跳过）。
4. 改动构建/打包/手册/合同路径时：`.\cloudos\tests\native-packaging.ps1` 与 `.\cloudos\tests\cloudos-contract.ps1` 通过（用 PowerShell 执行，不要从 Bash 调 PowerShell）。
5. 相关文档（`README.md` / `BUILD.md` / `DEPLOY.md` / `AGENTS.md`）已同步更新。
6. 工作区干净（`git status --short` 无多余文件），提交信息规范，未泄露任何密钥或凭据；已按 8.1 节确认**没有提交任何脏文件**。

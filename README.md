# OpenTCI（opentci）

[![CI](https://github.com/MatrixClass/OpenTCI/actions/workflows/ci.yml/badge.svg)](https://github.com/MatrixClass/OpenTCI/actions/workflows/ci.yml)

> **状态：待完善（Work in Progress）**
> 本 README 为初稿，项目介绍、架构说明、快速开始与部署流程等内容均待补充。

## 项目简介

OpenTCI 是一套云桌面 / 终端计算基础设施项目，涵盖系统镜像构建、管理服务、终端代理与桌面/图形客户端等组件。（详细定位与核心特性待补充）

## 目录结构

| 目录 | 说明 |
| --- | --- |
| `cloudos/` | CloudOS 系统侧：核心后端（`core/`）、ISO/系统构建（`builder/`）、引导与固件（`boot/`、`firmware/`）、Windows 驱动（`windows/`）、systemd 配置与测试 |
| `manager/` | 管理服务（`cmd/cluster-server`、`cmd/clusterctl`、核心包 `manager/`）及原生桌面管理端（`desktop/`） |
| `guestool/` | 终端/客户机代理与辅助工具（`guestool-windows`、`guestool-linux`、`guestoolctl`、数据挂载与修复工具等） |
| `cloudos-client/` | Electron + Vue 3 桌面客户端 |
| `desktop-ui/` | 原生 Go 桌面程序共享 UI 组件库（基于 mygo） |
| `packaging/` | Linux `.deb` 与 Windows NSIS 安装包构建脚本 |
| `shared/` | 多个 Go 模块共享的基础库（自动加入、发现、缓存布局、VHDX 等） |

### CloudOS 启动选单管理员登录

- 本地选单中启动选中系统（底部「启动」按钮、卡片启动按钮或回车）无需管理员登录；启动、状态检查与系统发现等启动链路保持免登录。
- 点击底部「设置」或除启动外的管理功能（重启、关机、镜像信息、更多操作、添加/更多镜像、卡片编辑菜单、存储管理等）会强制弹出管理员登录；管理员账号为 `admin`，默认密码为 `OpenTCI@123`。
- 主进程同步对所有管理类 IPC（维护写操作、桌面模式/快照/映像变更、原生磁盘操作、同传与便携盘操作、重启/关机等）校验管理员会话；登录会话绑定当前页面文档，页面跳转或重启后自动失效，连续输错 5 次锁定 30 秒。部署后如需修改默认密码，请更新 `cloudos-client/electron/main/cloudos-admin-auth.ts` 中的密码哈希与盐后重新构建 `cloudos-client`。

## 文档导航

- [BUILD.md](./BUILD.md) — 编译文档（工具链、分模块构建、统一打包、ISO 与 staging 构建）
- [DEPLOY.md](./DEPLOY.md) — 部署文档（管理端、终端代理、CloudOS 安装、局域网同传与安全注意事项）
- [AGENTS.md](./AGENTS.md) — 开发规范（面向 AI 编码智能体与贡献者的代码、测试、文档与 Git 约定）

## 构建与测试（初稿，待完善）

仓库包含多个独立 Go module，未使用 `go.work`，构建与测试时需进入对应目录并设置 `GOWORK=off`：

```bash
cd manager && GOWORK=off go build ./... && GOWORK=off go test ./...
cd guestool && GOWORK=off go build ./...
```

- 跨平台打包入口：`packaging/build.py`（详见脚本 `--help`）。
- 合同/打包校验脚本：`cloudos/tests/` 下的 PowerShell 测试。
- 各子模块完整的环境依赖（Go 工具链版本、Zig、NSIS 等）与命令待补充。

## 文档

随包手册位于 `cloudos/manuals/` 与 `guestool/manuals/`。其余设计文档与归档资料暂未纳入本仓库（待完善）。

## 许可证

本项目采用 **GNU General Public License v3.0（GPLv3）** 开源，完整条款见 [LICENSE](./LICENSE)。

- 你可以自由地使用、修改和分发本项目；
- 分发本项目或基于本项目的衍生作品时，须以 GPLv3 兼容的许可证公开相应源码并保留版权与许可声明；
- 本软件按“现状”提供，不附带任何明示或默示的担保。

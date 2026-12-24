# CloudOS 核心

`clouddesktop/cloudos/core` 是独立的 Go 1.26 模块。它提供本机启动、安装、采集、镜像维护、同传及系统辅助程序。独立构建须保留 `../../shared/`：`go.mod` 的本地 `replace` 仅指向 `clouddesktop/shared`，用于只读 VHDX 元数据解析、缓存路径和交接协议。核心不引用 Guestool，离线启动不需要受管代理或管理服务器。

## 构建与测试

在本目录执行。以下为 PowerShell 示例；测试在宿主平台运行，交叉编译不代表已在目标系统运行。

```powershell
$env:GOWORK = 'off'
$env:CGO_ENABLED = '0'
$env:GOARCH = 'amd64'
go build ./...
go test -count=1 -timeout=180s ./...

$env:GOOS = 'linux'
go build ./cmd/...
go list -deps ./cmd/cloudos-runtime
go build -trimpath -o bin/cloudos-runtime ./cmd/cloudos-runtime
$env:GOOS = 'windows'
go build -trimpath -o bin/cloudos-vhdxprep.exe ./cmd/cloudos-vhdxprep
Remove-Item Env:GOOS
```

- `cmd/` 包含 CloudOS 核心命令和 `tci-vhdx`，不同平台的可构建命令由 Go 文件约束决定。更新 initrd 时应使用本模块构建的 Linux/amd64、禁用 CGO 的 `cloudos-linux-root` 和 `cloudos-linux-shutdown`，两者的构建路径和角色会被核对。
- `cloudos-vhdxprep` 仍由核心构建。Windows 本地服务 `CloudOSDataMount` 和 `CloudOSGuestRepair` 改由 [Guestool](../../guestool/README.md) 独立构建，不属于管理代理。[Live/staging 构建器](../builder/README.md)可从 Guestool 源码或 `CLOUDOS_WINDOWS_HELPERS` 预制目录取得个人盘程序及说明，这不是核心 Go 模块依赖。
- `internal/disklayout` 的 `check-source` 预检和安装后内容回读共用清单：`usr/lib/systemd/systemd`、`usr/local/libexec/cloudos-runtime`、`usr/local/libexec/cloudos-systems`。Linux 下以 root 运行 `go test -count=1 ./internal/disklayout -run 'TestInstallerSource|TestInstalledExecutableReadback'` 可验证临时目录夹具；无需真实磁盘。
- `integration/landist`、`integration/layerboot`、`integration/usbmedia` 包含集成测试及专用工具。部分测试需要明确启用和额外的只读夹具、固件、工具或一次性环境；跳过不代表已验收。仓库配套资源位于 `../tests/` 和 `../firmware/`。`.qa-stage2` 是仅用于 Linux 的导入实验，未包含在 `./...` 中，不随产品安装，不要在生产设备上执行。

## 运行时边界

`cmd/cloudos-runtime/main.go` 分发命令和内部 worker。`response.go` 处理协议 1：普通请求的标准输出为单条 JSON，桌面进度逐行写标准错误。退出码 0 表示成功，1 表示执行或请求处理失败，2 表示用法或命令参数错误。`maintenance.go` 校验请求、环境和能力，再分派到 `maintenance_live.go`、`maintenance_installed.go`、`maintenance_storage.go` 及已有实例处理器。

Linux 下 `go list -deps ./cmd/cloudos-runtime` 的核心依赖包括 `desktop`、`systemcatalog`、`baseline`、`imagerelease`、`bootpolicy`、`factorynative`、`linuxstore`、`vhdx` 和 `lanservice`。同传由 `lancontrol` 接入，`lanservice` 配合 `distnet`、`distchunk` 和 `linuxlan` 在后台处理传输与核验；短期 CLI 请求不接管大文件摘要校验。

| 入口 | 保留原因与兼容边界 |
| --- | --- |
| `desktop-*`、`desktop-lan`、`desktop-portable-*`、`maintenance` | 本机 GUI 的桌面、同传、移动介质及维护接口。`internal-lan-worker` 和 `internal-portable-worker` 仅供内部任务使用。 |
| `wait-x`、`gui`、`boot-select` | 分别由 GUI 服务和启动选单服务使用。`gui.go` 仍从 `/opt/tci/cloudos/admin-client` 启动 Electron，源码目录改名不改变部署路径。 |
| `discover`、`diagnostics`、`native-*`、`layer-*`、导入、快照和 `materialize` | 兼容旧 GUI、CLI、启动与集成测试；不将其作为简化桌面的新入口。 |
| `boot-menu`、`download-image`、独立 QCOW2 与 VHDX 子盘命令 | 后续清理候选，本次保留协议和命令名。`boot-menu` 返回 GUI 接管提示；`download-image` 仅在显式调用时访问已有 `/api/agent/images/…/download` 接口。移除前需核对外部脚本和历史版本调用方。 |

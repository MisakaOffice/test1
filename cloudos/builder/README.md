# CloudOS 介质构建

标准目标是 Debian Bookworm amd64 Live ISO。构建机需安装 Debian `live-build`、`rsync`、与 `guestool/go.mod` 兼容的 Go 工具链，以及项目所需的 Node.js/npm。在专用、可信的 Debian 构建环境中，从仓库根目录执行：

```bash
(cd admin-client && npm ci && npm run build)
sudo bash cloudos/builder/build-live-iso.sh
```

前端必须有 Linux 版 Electron（`admin-client/node_modules/electron/dist/electron`）。构建账户需能访问上述工具、网络镜像站和项目文件。在 Windows 上运行 `cloudos/builder/build-cloudos-staging.ps1` 只生成叠加文件归档，不是可启动 ISO，也不替代 Linux Electron 或完整的只读安装源。

- `config/` 存放 Live 配置；`cloudos/systemd/` 是单元文件的唯一来源。Live 构建每次在 `cloudos/build/live-build/config/includes.chroot/` 重建载荷，只从源模板取明确需要的策略文件，旧的脚本、工具和二进制缓存不会混入镜像。
- 标准构建使用 Debian 签名 shim/GRUB、Go 安装器和运行时，随附 `cloudos-vhdxprep.exe` 和 `cloudos-datamount.exe`。不构建或复制实验 `CloudOSLayer.efi`、`cloudos-driverprep.exe`，无需为此安装 Clang/LLD。实验的独立过程见[固件开发说明](../firmware/uefi/README.md)。
- GUI 使用非 root 的 `tci` 账户。保留 `live-config.noroot` 和 `live-config.nottyautologin`；不要分发终端凭据、磁盘登记信息、Windows 或 WinPE。
- Live 镜像随附 `cloudos-lan-provision`，在 `/usr/local/sbin` 中必须为 `root:root 0700`；Windows staging 归档不作为 Unix 权限来源。首装仍须在目标机绑定本机磁盘和可信 Windows 引导资产，通用介质不预置任何机器的策略。参见[局域网同传指南](../../docs/cloudos-lan-guide.zh-CN.md)。
- ISO 输出为 `cloudos/output/cloudos-live-amd64.iso`。发布前回读校验和并在独占测试台验证默认冷启动、GUI 点击与文本终端；不要把构建成功当作 Windows 已启动。见[试点指南](../../docs/cloudos-single-ssd-pilot.md)和[介质验收记录](../../docs/cloudos-single-ssd-pilot-validation.md)。
- 构建钩子调用 `cloudos-install check-source --source-root /`，共用安装器的目录权限、内核、initramfs、Debian 包与签名检查，不读取目标盘或更改 UEFI。重打包现有 ISO 时也应在最终 SquashFS 的只读挂载点执行同一检查；此步骤不代替拔 ISO 冷启动。

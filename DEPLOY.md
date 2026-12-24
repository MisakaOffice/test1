# OpenTCI 部署文档

> **状态：待完善（Work in Progress）**
> 本文按当前代码与打包脚本整理。生产环境上线前的高可用、反向代理、证书签发与灰度流程仍待补充。

## 1. 部署组件与拓扑概览

OpenTCI 由以下可独立部署的角色组成（编译产物获取方式见 [BUILD.md](./BUILD.md)）：

| 角色 | 程序 / 包 | 运行位置 | 说明 |
| --- | --- | --- | --- |
| 管理服务（Manager） | `cluster-server`（Linux deb `cloudos-cluster-server` 或 Windows 二进制） | Linux 服务器或 Windows 管理机 | 核心管理服务，默认监听 TCP `9843`，SQLite 持久化，首次启动生成 `cluster.json` |
| 管理桌面端 | `cluster-desktop`（deb `cloudos-cluster-desktop` 或安装包） | 管理员桌面（Linux / Windows） | 原生 GUI，可内嵌独立运行（本机起服务），也可远程连接已有 `cluster-server` |
| 终端代理（Guestool） | `guestool-linux` / `guestool-windows`（Windows 服务名默认 `TCIGuestool`） | 受管终端 / 客户机 | 接收管理端任务；可按配置执行自动加入、开关机协助等 |
| 终端托盘客户端 | `guestool-desktop` | 终端用户会话 | 系统托盘常驻（`-tray`），依赖同版本 `guestool` 服务包 |
| 命令行工具 | `clusterctl` / `guestoolctl` | 运维机 / 终端 | 管理端 CLI 使用 `CLUSTER_TOKEN` 或 `-token-file` 鉴权 |
| CloudOS 系统镜像 | `cloudos-live-amd64.iso`（及 staging 叠加归档） | 物理终端 / UEFI 虚拟机 | Live 系统 + 核心运行时 + 管理客户端；提供本地安装与同传能力 |

---

## 2. 管理服务部署

### 2.1 Linux 部署（推荐：deb + systemd）

1. 安装服务端包：

   ```bash
   sudo dpkg -i cloudos-cluster-server_1.0.0_amd64.deb
   ```

   包内容：`/usr/bin/cluster-server`、`/usr/bin/clusterctl`、单元 `/usr/lib/systemd/system/cloudos-cluster-server.service`。

2. 首次初始化配置（可选）：

   ```bash
   sudo systemctl start cloudos-cluster-server   # 首次启动会自动生成配置
   sudo systemctl stop cloudos-cluster-server
   ```

   - systemd 单元特性：`DynamicUser=yes`，`StateDirectory=cloudos-cluster`（自动创建 `/var/lib/cloudos-cluster`，权限 `0700`），`UMask=0077`，服务文件读取 `/var/lib/cloudos-cluster/cluster.json`。
   - 也可以用二进制手动初始化后退出（不启动监听）：
     `sudo /usr/bin/cluster-server -dir /var/lib/cloudos-cluster -init`

3. 编辑 `/var/lib/cloudos-cluster/cluster.json`：

   ```json
   {
     "listen": "0.0.0.0:9843",
     "public_url": "https://mgr.example.internal:9843",
     "cert_file": "/etc/cloudos/certs/server.crt",
     "key_file": "/etc/cloudos/certs/server.key",
     "disable_auto_join": false
   }
   ```

   字段说明（未列出的令牌字段首次运行自动生成随机值并写回）：

   | JSON 字段 | 默认值 / 行为 | 说明 |
   | --- | --- | --- |
   | `listen` | `"127.0.0.1:9843"` | TCP 监听地址。局域网访问需改为 `0.0.0.0:9843`（或内网网卡 IP） |
   | `cert_file` / `key_file` | 空 = 明文 HTTP | 设置 `cert_file` 后启用 TLS（最低 TLS 1.2）；留空则不启用 |
   | `public_url` | 未设 | **启用 TLS 时必须配置**为客户端实际可访问的 HTTPS 地址（代码在 TLS 模式下把 `public_url` 作为对外服务地址） |
   | `admin_token` / `viewer_token` / `enrollment_token` | 自动生成随机 hex | 管理员 / 只读 / 终端入组网令牌；请做好备份并限制文件读取权限 |
   | `disable_auto_join` | `false` | 置 `true` 可关闭终端自动加入 |

   **权限注意**：由于使用 `DynamicUser=yes`，`cluster.json` 属主应为服务动态用户且权限保持 `0600`。若用 root 编辑器替换文件导致属主变成 `root:root 0600`，动态用户服务将读不到配置；修改后用 `chown` 调整为目录属主（可 `stat -c '%U:%G' /var/lib/cloudos-cluster` 查看）并 `chmod 600`。

4. 证书与防火墙检查：若使用 `cert_file`/`key_file`，确保证书文件对服务进程可读（放在 `/etc/...` 下时注意父目录权限，避免放在 `/root` 下）；放行内网 TCP `9843`。若使用 netboot 网络引导，还需按网络环境放行 DHCP/TFTP 相关端口并保证网络中无冲突 DHCP（具体网段配置待补充）。

5. 启动与开机自启：

   ```bash
   sudo systemctl enable --now cloudos-cluster-server
   sudo systemctl status cloudos-cluster-server
   sudo journalctl -u cloudos-cluster-server -b -f
   ss -lntp | grep 9843
   ```

### 2.2 服务端运维命令与数据备份

```bash
# cluster-server 参数
cluster-server -dir <数据目录>             # 默认 /var/lib/cloudos-cluster
cluster-server -dir <数据目录> -init        # 只生成/检查 cluster.json 后退出
cluster-server -dir <数据目录> -backup <新文件路径>  # 备份 SQLite 到新文件后退出（不启动服务）

# clusterctl 使用示例（管理令牌从环境变量或 -token-file 读取）
export CLUSTER_URL=https://mgr.example.internal:9843
export CLUSTER_TOKEN='<admin_token>'
clusterctl status
clusterctl watch
clusterctl notify -ids 1,2 -message "维护通知"
# 破坏性/变更类操作需要显式加 -confirm，例如：
# clusterctl reboot -ids 1 -minutes 5 -confirm
```

建议备份流程：在维护窗口执行 `cluster-server -dir /var/lib/cloudos-cluster -backup /backup/cluster-YYYYMMDD.db`，连同 `cluster.json`（含令牌）一起离线归档；恢复与升级演练流程待补充。

### 2.3 Windows 部署管理端（二进制或 NSIS 安装包）

安装 `cloudos-cluster-<version>-windows-amd64-setup.exe`（需 64 位 Windows、管理员权限）：

- 安装目录固定为 `%ProgramFiles%\CloudOS\cluster\`（当前目录名仍为 `cluster`），包含：
  - `cluster-server.exe`、`clusterctl.exe`、`cluster-desktop.exe`
  - `netboot\`（`ipxe.efi`、`undionly.kpxe`）与 `ipxe\`（许可证及对应源码包）
  - `Uninstall.exe`，开始菜单快捷方式 `CloudOS Cluster.lnk`
- **注意**：Windows 安装包**不会**把 `cluster-server` 注册成 Windows 服务。在 Windows 上运行服务端需手动执行（或用任务计划程序/NSSM 等自行托管）：

  ```powershell
  & "$env:ProgramFiles\CloudOS\cluster\cluster-server.exe" -dir "C:\ProgramData\OpenTCI\cluster"
  ```

- 也可以直接运行 `cluster-desktop.exe` 使用内嵌独立模式（无需单独跑服务）：
  - 默认数据目录：`os.UserConfigDir()/CloudDesktop/cluster`（Windows 为 `%AppData%\CloudDesktop\cluster`，Linux 为 `~/.config/CloudDesktop/cluster`）。
  - 连接远程管理服务：
    ```powershell
    $env:CLUSTER_TOKEN = '<admin_token>'
    & .\cluster-desktop.exe -server "https://mgr.example.internal:9843"
    ```
    也可启动后在界面的“服务地址”与连接设置中填写地址和令牌。

---

## 3. 终端代理（Guestool）部署

### 3.1 Linux 终端

1. 安装服务包与（可选）桌面托盘包：

   ```bash
   sudo dpkg -i cloudos-guestool-service_1.0.0_amd64.deb
   # 有图形界面的终端再装桌面端（要求 service 版本严格一致）：
   sudo dpkg -i cloudos-guestool-desktop_1.0.0_amd64.deb
   # 若缺 GTK3 / 字体依赖：sudo apt-get -f install
   ```

2. **必须先创建配置文件**：`cloudos-guestool-service` deb **不包含** `/etc/guestool/agent.json`。systemd 单元配置为：
   - `User=root`
   - `Environment=CONFIG_PATH=/etc/guestool/agent.json`
   - `ExecStart=/usr/bin/guestool-linux`（程序从 `CONFIG_PATH` 读取配置）
   - `RuntimeDirectory=guestool`、`UMask=0077`

   参考模板在仓库 `guestool/packaging/agent.example.json`：

   ```bash
   sudo install -d -m 0700 /etc/guestool
   sudo install -m 0600 guestool/packaging/agent.example.json /etc/guestool/agent.json
   sudoedit /etc/guestool/agent.json
   ```

   关键字段（结构体定义见 `guestool/internal/agent/service.go`）：

   | 字段 | 说明 |
   | --- | --- |
   | `server_url` | 管理服务地址（如 `https://mgr:9843`）；留空时可配合发现机制 |
   | `auto_join` | 是否自动请求加入网络。**仅在可信网络中开启** |
   | `enrollment_token` / `join_secret` / `server_pin` | 入组网凭据、加入密钥与服务端指纹绑定信息 |
   | `allow_power` / `allow_return` | 是否允许远程电源操作 / 返回操作（默认 `false` 更安全） |
   | `allow_discovery` / `discovery_interface` | 是否开启局域网发现及指定网卡 |
   | `cloudos_default_boot_confirmed` | CloudOS 默认启动确认标志 |
   | `agent_mode` | 默认 `"guest"` |
   | `state_dir` / `instance_id` | 本地状态目录与实例标识（留空由程序默认处理） |

3. 启动并检查：

   ```bash
   sudo systemctl enable --now guestool-linux
   systemctl status guestool-linux
   journalctl -u guestool-linux -b -f
   ```

   桌面端安装后会生成 `/usr/share/applications/cloudos-guestool-desktop.desktop` 和 `/etc/xdg/autostart/cloudos-guestool.desktop`（以 `-tray` 参数随用户登录自启）。

### 3.2 Windows 终端（NSIS 安装包 `cloudos-guestool-<version>-windows-amd64-setup.exe`）

安装路径：`%ProgramFiles%\CloudOS\guestool\`，文件包括 `guestool-windows.exe`、`guestoolctl.exe`、`guestool-desktop.exe`、`windows-service-install.ps1`、`agent.example.json`、`Uninstall.exe`。

**交互式安装**：安装器会依次弹窗询问：
1. 是否启用 Guestool 服务并开机启动（启用后会请求局域网内管理端批准）。确认后调用内置脚本注册服务。
2. 是否在用户登录时自启托盘程序（在开始菜单“启动”文件夹创建 `CloudOS Guestool.lnk` 指向 `guestool-desktop.exe -tray`）。

**静默安装 `/S` 的重要差异**：
脚本对 `IfSilent` 跳过了服务注册步骤，托盘自启弹窗在静默下取默认值 `No` 也跳过。因此静默安装**只复制文件、不写服务和自启项**，需在安装后手动执行服务脚本：

```powershell
# 管理员 PowerShell 执行；脚本默认参数如下，可按需覆盖 -ConfigPath / -ServiceName
powershell.exe -NoProfile -NonInteractive -File `
  "$env:ProgramFiles\CloudOS\guestool\windows-service-install.ps1" `
  -BinaryPath "$env:ProgramFiles\CloudOS\guestool\guestool-windows.exe"
```

服务安装脚本行为（`guestool/packaging/windows-service-install.ps1`）：

- 默认服务名 `TCIGuestool`，重复注册会直接报错并保留原配置（`Service already registered`）。
- 默认配置路径 `%ProgramData%\TCI\Guestool\agent.json`：若不存在会自动创建，初始内容为 `{"auto_join":true,"allow_power":false}`，目录 ACL 收敛为仅 `SYSTEM` 与 `Administrators` 完全控制；同时校验配置目录属主可信、拒绝重解析点。
- 修改 `%ProgramData%\TCI\Guestool\agent.json` 后重启服务生效：

  ```powershell
  Get-Service TCIGuestool
  Restart-Service TCIGuestool
  ```

**卸载注意**：卸载器检测到 `TCIGuestool` 服务仍存在时会中止卸载，要求先停止并注销服务。卸载前先执行：

```powershell
Stop-Service TCIGuestool
sc.exe delete TCIGuestool
# 确认服务已删除后再运行 Uninstall.exe
```

### 3.3 终端单独离线工具包

`build-windows-helpers` 生成的目录（含 `cloudos-guest-repair.exe`、`cloudos-datamount.exe`、`install.ps1`、`SHA256SUMS` 与手册）用于客户机离线挂载与修复场景，详细步骤见随包手册 `guestool/manuals/repair.md` 与 `guestool/manuals/datamount.md`。上线前请务必核对 `SHA256SUMS`。

---

## 4. CloudOS 系统侧部署

### 4.1 Live ISO 启动

1. 用 Rufus（DD 模式）、balenaEtcher 或 Linux `dd` 将 `cloudos-live-amd64.iso` 写入 U 盘，或挂载为虚拟机光驱。
2. 使用 UEFI 模式启动（默认配置面向 x86_64 UEFI 与 Secure Boot 签名加载链，首次实机启用 Secure Boot 需按项目验收流程核验）。
3. Live 环境参数（由构建脚本固定）：主机名 `cloudos`、用户 `tci`、禁用 root 直登与自动 tty 登录（`live-config.noroot live-config.nottyautologin`）。
4. 随包手册在运行系统内的位置：`/usr/local/share/doc/cloudos/`（`single-ssd-pilot.md`、`cloudos-lan-guide.zh-CN.md`、`installer.md`、`winpe.md`）。

### 4.2 安装到物理磁盘（单盘布局）

- 磁盘布局：GPT 四分区的顺序为 ESP → MSR → Linux 根分区（CloudOS，含安装池）→ NTFS `WINCACHE`；**无第五分区**，单盘容量预算示例与保护阈值见 `cloudos/manuals/installer.md`。
- 安装前置条件（来自 `installer.md`）：
  - 需要一个**精确、只读挂载**的可信完整 CloudOS 源树（合并基础层与 CloudOS 层、保持权限/软链/xattr/包数据库），不能直接用正在运行的 Live 根 `/` 或仅一层增量 SquashFS。例如挂载到 `/run/cloudos-install-source`。
  - 源树内需包含已签名的 `shim-signed`、GRUB 与匹配的 Debian `linux-image` + initramfs 及完整包记录，且运行时包含打包后的代理。
  - 安装环境工具依赖：`util-linux`、`coreutils`、`udev`、`dosfstools`、`e2fsprogs`、`ntfs-3g`、`dpkg`、`sbsigntool`、`grub-common`。
- 命令流程（root 执行）：

  > ⚠️ **高危操作警告**：`cloudos-install` 会重新分区并格式化目标物理磁盘；加 `--erase-existing` 会覆盖整盘数据。务必先用只读 `inspect` 核对磁盘设备与计划，确认无业务数据后再执行 `install`。

  ```bash
  # 1. 只读预检，输出计划与 confirmation 令牌（不写盘）
  cloudos-install inspect --target /dev/sdX \
    --source-root /run/cloudos-install-source --cloud-gib 12 --register-uefi

  # 2. 用户确认整盘擦除时，inspect 需额外加 --erase-existing

  # 3. 用完全相同的参数加 --apply --confirm <预检输出的 confirmation> 执行
  cloudos-install install --target /dev/sdX \
    --source-root /run/cloudos-install-source --cloud-gib 12 --register-uefi \
    --apply --confirm '<confirmation>'
  ```

- 安装结果要点：
  - 写入 shim/GRUB 到 P1 的 `EFI/debian`，生成基于 PARTUUID 的 `fstab`、`/etc/tci/native-vhdx.json`（`0600`）与 `/etc/tci/cloudos-fleet.json`（全新安装默认 `auto_join: true`，`0600`；已有手动配置不覆盖）。
  - `--register-uefi` 会新建一个 `Boot####` 指向 `\EFI\debian\shimx64.efi` 并放到启动顺序首位（不重排无关项、不设置 `BootNext`）。
  - 安装程序报告 `"layout": "installed"` 与 `firstBootVerified: false` 表示**仅完成固件读回，尚未经过冷启动验证**——部署后必须做一次实机冷启动验收。
  - 断电或中途失败不会自动重试/回滚；重新上电后先重新 `inspect`，不要直接复用旧 confirmation。
  - PXE RAM 引导拉取源在特定条件下才向目标写入 `BOOTIF`、`cloudos.manager`、`cloudos.join` 内核参数；具体无人值守装机链路待补充。

### 4.3 局域网同传与批量下发（概要）

详细操作规范以 `cloudos/manuals/cloudos-lan-guide.zh-CN.md` 为准，部署侧需牢记的安全与运维原则：

- **本机确认**：新版同传的发送、接收、登记和清除都要求终端本机确认，不再发放一次性操作员令牌；脚本/内部 worker 不作为绕过 GUI 核对的操作入口。
- **双向核对指纹**：发送端核对目标终端名/IP/指纹；接收端核对邀请中的**完整来源指纹**与发送机本机指纹，确认目标版本与安装影响后再接受。发现终端或收到邀请**不代表授权写盘**。
- **版本概念**：`V0` 为出厂母版，`V1 rN` 为已发布修订；修订号相同但发布 ID 不同不能视为已同步。同传保留来源修订与发布 ID。
- **收尾条件**：进度 100% 不代表安装完成；须等接收端显示“可拔网线启动”且发送端收到安装回执后再收尾。同传本身不自动重启机器。
- **断点续传与超时**：中断选“暂停任务／保留断点”，恢复后由发送端重新邀请同一发布；只有已提交但回执丢失时才补回执。连续 12 分钟无响应的掉线设备会被单独标记，不影响其余设备。
- **旧 V1 发布身份登记**：旧版 V1 无发布身份时，只在**一台选定的参考机**上登记 `V1 r1`，不要在每台终端各自登记（会形成不同发布谱系）。

### 4.4 WinPE 辅助维护（`cloudos-vhdxprep.exe`）

`cloudos-vhdxprep.exe` 是打包在 ISO `/usr/local/share/cloudos/windows/` 的**维护工具而非安装器**，不会分区、格式化或写入 VHDX 内容。默认 dry-run，显式加 `--apply --confirm-disk <目标磁盘GPT GUID>` 才落盘。仅适用于满足严格前提的微软 ADK x64 UEFI WinPE 环境（只读挂载 Windows 卷、关闭休眠/快速启动、固定 VHDX 相对路径与定位器等）。具体参数和限制严格参照 `cloudos/manuals/winpe.md`，切勿跳过预检强行执行。

---

## 5. 部署验收清单（初稿，待完善）

- [ ] `cloudos-cluster-server` 服务存活，`9843` 端口监听符合预期，`cluster.json` 权限与属主正确，TLS 模式下 `public_url` 与实际访问地址一致。
- [ ] `clusterctl status` 与 `cluster-desktop`（远程模式 `-server`）可正常连接管理端。
- [ ] `cluster-server` SQLite 备份命令跑通，备份文件可正常读取。
- [ ] Linux 终端 `/etc/guestool/agent.json` 权限为 `0600`，服务读取配置正常并在管理端可见；Windows 终端 `TCIGuestool` 服务运行且配置目录 ACL 仅 `SYSTEM`/`Administrators` 可访问。
- [ ] 终端自动加入（`auto_join`）与远程电源（`allow_power`）权限按最小化原则开启。
- [ ] CloudOS 安装目标机完成一次完整的冷启动验收（安装器返回 `firstBootVerified: false` 后必须实测），Secure Boot 策略符合预期。
- [ ] 局域网同传从端到端跑通一次“发送—指纹核对—回执”闭环。

## 6. 待补充项

- 生产 HTTPS 证书签发/轮换流程与 `public_url` 域名规划。
- Windows 上托管 `cluster-server` 的开机自启方案（NSSM / 计划任务模板）。
- 无人值守 PXE 装机与实例引导管理器（`CLOUDOS_INSTANCE_*`）的生产下发流程。
- 多网段/跨 VLAN 部署的防火墙端口矩阵与 iPXE 网络拓扑示例。

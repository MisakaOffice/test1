# CloudOS Cluster 与 Guestool

Cluster 和 Guestool 是独立产品。管理和被管桌面使用 Go + MyGo 原生组件，构建使用 `mygo_nowebview`，不依赖 Electron 或原 TCI 后台。配套 ISO 另带独立的 `cloudos-fleet` 服务，默认不启用管理，不改变本机选单。

## 1.3.0：映像管理与同传准备

1. 先按「首次连接」和「按电脑批量切换系统」完成配对。在同一映像的不同机器上配置相同别名，例如 `lab`。如需跨系统还原保留 Guestool 身份，另按 Guestool 说明配置每机、每实例独有的非还原 `state_dir`；不要克隆该目录。
2. 打开「映像管理」，按别名、分组筛选。选择在线 CloudOS 的源系统，查看每机的版本差、冲突和阻塞原因。`V1 r7` 对 `V1 r4` 落后 3 版，不等于传输 3 个文件。指纹来自已登记的发布元数据，不是对磁盘重新计算的校验结果，也不保证两端拥有完整的共同历史。没有真实清单时显示未知，不等同于空机。
3. 「准备目标机」仅请求已授权的系统返回 CloudOS；先保存使用者的工作。待目标上线后重新核对勾选项。在收发端的 CloudOS 配置中显式启用 `allow_lan_prepare`，重启代理。进入「准备同传角色」核对源、接收端和阻塞原因；仅就绪行会生成同一批次的任务。版本、指纹、启动会话或任务状态变化时重新预检。
4. `lan_sender` / `lan_receiver` 的成功只表示已进入角色，仍可能在核验映像。查看各机同传状态，**在本机**核对对端、选择拓扑、发送邀请和确认接收。管理端不会代为授权、安装、强制退出或丢弃工作层。导入 Windows、空机和新实例只能按本机支持范围操作。无法核实的回执要先到本机检查，不要重复提交。

命令行与桌面共用 `POST /api/manage/lan/plan`（只读身份也可用）和 `POST /api/manage/lan/prepare`（仅管理员）。每批 1–128 台接收机；预检摘要有效期 120 秒，提交一次即失效，不能通过普通派发接口绕过。`-instance` 是源实例 ID，不是别名。

```text
clusterctl lan-plan -source 1 -instance main -ids 2,3
clusterctl lan-prepare -source 1 -instance main -ids 2,3 -digest <上一步的digest> -confirm
```

## 1.2.0：按电脑批量切换系统

1. 先按下文「首次连接」配置 Cluster。升级已有服务前备份数据库及配置；首次启动保留旧终端编号、分组、凭据与记录，旧代理列为 `legacy`，只支持原有任务。对同一数据库不要同时运行新旧管理服务。
2. 在已经安装到硬盘的 CloudOS 上按 [CloudOS 代理配置](../cloudos/core/cmd/cloudos-fleet/README.md) 创建 root 专用 `/etc/tci/cloudos-fleet.json`，运行 `systemctl enable --now cloudos-fleet.service`。配置变更后重启该服务。新设备使用登记令牌；已有设备从该行「指令」选择配对，签发 `cloudos` 实例的一次性码。Live/PXE 环境不以永久设备身份接入。服务只出站访问 Cluster，不在终端开放管理端口。
3. 查看上报的系统实例 ID，在每台机的 `aliases` 中把不同 ID 映射为同一别名（如 `office`），确认模式与映像修订可用，再按需开启 `allow_boot` 和 `allow_power`。别名精确匹配，大小写近似的重复项也视为冲突。没有别名映射时使用本机清单名称。
4. 在管理端为每个 Windows/Linux 实例分别签发配对码，有效期 10 分钟，同一实例重新签发即作废旧码。将 `instance_id`、同一块物理网卡的 `mac`、`server_url` 和作为 `enrollment_token` 的配对码写入该系统的受保护 Guestool 配置（Windows：`%ProgramData%\TCI\Guestool\agent.json`；Linux：`/etc/guestool/agent.json`），重启对应服务。已登记的旧实例需核对后撤销并使用干净配置，禁止复制终端令牌。配对码只用于指定设备、系统类型和实例；发现、同 MAC 和同 IP 均不能替代配对。
5. **返回必须先人工验证默认启动项。** 先在本机验证正常重启确实回到该设备的 CloudOS，才可在 Guestool 同时开启 `allow_power`、`allow_return`、`cloudos_default_boot_confirmed`。默认关闭，修改启动项后需重新核对。返回请求会安排 60 秒后重启，不改固件或 BCD。请先通知使用者保存工作。详见 [Guestool 配置](../guestool/README.md)。
6. 勾选设备，选择「启动系统」或「返回 CloudOS」。核对每台设备预检结果后提交。已在目标实例和模式时跳过；离线时先单独请求唤醒，待心跳恢复后再提交。未授权、未绑定、缺少修订、模式不符或有未决任务的设备不会执行。模式参数要求匹配本机清单，不会远程切换还原策略、覆盖工作层或合并草稿。导入 Windows 清单按普通还原启动显示，不是对上次运行模式的实测。
7. 任务中心可按批次筛选。`waiting_cloudos` 等待新的 CloudOS 会话，`waiting_guest` 等待目标实例；`verified` 表示指定实例的新启动会话完成了上线核验（单独返回只要求 CloudOS 新上线），不是对系统盘内容或应用可用性的证明。已下发步骤不会自动重放。可取消未下发步骤；结果不明时必须先核对本机，再人工解除锁定，状态记为 `unverified` 而非成功。

管理 API 复用 `/api/manage/snapshot`、`/watch` 与 `/dispatch`，新增仅管理员可用的 POST `/api/manage/pair`、`/api/manage/revoke`、`/api/manage/resolve`。受管端使用 `/api/agent/register`、`/heartbeat`、`/tasks?boot_id=…` 和 `/tasks/{id}/progress`。目标系统凭据和启动会话分别校验，交接质询不在管理快照、审计或安装介质中展示。网络断开不会阻塞本机选单。

**交付边界：** 还原点回滚、改模式、映像更新和同传写盘仍在本机操作。1.3 起，回到原系统的新启动会话、错误目标或质询期间再次重启，均标为 `uncertain`，不会自动重放。版本化工厂 Windows 的 `keep` 会创建或继续映像草稿，因此不作为普通不还原模式远程启动。通用母盘、导出、同传和还原前不得封入实际凭据或配对码。丢失身份时需重新配对。

## 管理端桌面版 1.1.0：发现与网络部署

「主动发现」和「一键部署」使用运行桌面程序的电脑上的网卡，即使管理端连接远程服务也是如此。两者都不要求预先选中已注册设备。程序启动时不会自动发布 PXE。

1. 将管理机和目标机接入同一受信任、有 DHCP 的有线 IPv4 广播域。不要与其他 PXE 引导服务并用。部署网卡应只有一个部署子网，网段内其他选择网络启动的设备也可能收到引导。确认有权在该网段提供引导。
2. 「主动发现」选择网卡，点击「开始发现」。只查询主动响应的终端，不扫描所有 IP 或探测端口。CloudOS 打开网络同传接收模式；Guestool 1.1.0 在受保护的代理配置中设置 `"allow_discovery": true` 和 `"discovery_interface": "以太网"`（Linux 如 `enp3s0`），保存后重启代理。允许同链路组播 `239.255.68.36:45836/UDP`。发现结果仅供参考，同 IP 不能证明设备身份，不会自动注册或授权。
3. 「一键部署」选择配套的 `cloudos-live-amd64-pxe-1.3.0.iso` 和本机网卡，核对显示的 IP 及 CIDR 后点击「开始部署」。旧版 ISO 即便布局兼容也可能缺少网络安装源校验或进度回报。只使用经核对的可信镜像：管理端检查布局和文件头，不验证镜像发布者，不要在部署期间修改或移除 ISO。
4. 仅在部署网卡允许管理端接收 UDP 67、4011、69 及 TCP 9844，TFTP 数据连接使用动态 UDP 端口。程序不会改防火墙、路由器配置或 DHCP 租约。Linux 桌面版要有绑定低端口的权限，管理员可按需为已验证的 `/usr/bin/cluster-desktop` 设置 `cap_net_bind_service=+ep`，升级后重新检查。不建议以 root 运行整个桌面。端口被占用时先排查本机已有 DHCP/PXE 服务，不要停用现网 DHCP。
5. 终端选择 UEFI x64 IPv4 网络启动。当前 iPXE 引导文件不提供 Secure Boot 签名，需要固件信任该引导程序；建议内存至少 4 GiB。管理端展示各文件的传输进度及回执。「传输完成」不等于已安装；「已进入安装选单」后在目标机手动选盘、确认安装。选盘写入会清除该目标盘原有内容。若终端重新取得不同 IP 或服务已停止，回执可能无法关联。回执只表示终端报告的阶段，不证明安装后冷启动成功。
6. 关闭弹窗不会停止部署，可从标题栏「PXE 运行中」重新打开。完成后点「停止部署」或退出管理端。中途停止会中断下载，不会撤销目标机已开始的本地操作。引导和回执使用明文局域网协议，只在隔离且可信的部署网使用。

## 设备列表

默认打开「终端管理」，窗口标题为「云桌面控制台」。界面参考希沃云桌面控制台的单工作区布局：顶部为轻量页面导航；工具区在同一个白色容器内按「设备部署（主动发现、一键部署、设备信息、调整分组、移除终端）」与「通用功能（开机唤醒、关机、重启、返回 CloudOS、启动系统、发送通知、请求协助、映像管理、更多操作）」分组排列；搜索区和设备表格分成独立卡片。未勾选设备时功能按钮保持蓝色可点击，点击后给出「请先勾选」提示，而不会整块灰置。「更多操作」下拉只保留取消关机计划、导出诊断日志、刷新状态和重置筛选；单机重命名、配对实例、撤销绑定等收在行尾「指令」下拉中，不改变其他设备的勾选；「移除」需再次确认才撤销该终端凭据。弹窗只展示当前操作必需的信息：所选设备全部可执行时直接汇总结果，存在离线、不支持、冲突等才展开逐台预检。点「详情」查看硬件、资源用量、会话状态，以及设备类型、IP 类型、公网连接、云桌面版本、GuestTool 版本。指令仍需确认，远程协助仍需终端用户在场同意。

表格按「设备名称、工具连接、设备IP、公网连接、当前系统、设备类型、IP类型、云桌面版本、GuestTool版本、设备分组、操作」展示，窄窗口按列最小宽度自动隐藏次要列。公网连接未配置中继时明确显示「局域网」；设备类型、IP 类型、云桌面版本与 GuestTool 版本由终端上报（CloudOS 上报 `cloudos_version`/`device_type`/`ip_mode`，GuestTool 上报设备类型与 IP 模式），缺报时取合理回退或显示「—」。

搜索和 IPv4 区间只筛选本服务已注册的设备，不探测局域网。切换筛选会取消隐藏设备的勾选，点击列名排序。「导出列表」按当前排序导出全部筛选结果（包括未勾选设备和窄窗口隐藏的列），格式为 UTF-8 CSV。「更多操作 → 导出诊断日志」把终端快照、任务、审计和摘要导出为 JSON，不含任何令牌或配对码。平时每 10 秒刷新，确认指令期间暂停，可手动刷新。

## 首次连接

1. Windows 管理机安装 Cluster，或在 Linux 安装 `cloudos-cluster-desktop`。首次启动默认内嵌本机服务。在「连接设置 → 打开配置目录」找到 `cluster.json`。Windows 默认目录 `%APPDATA%\CloudDesktop\cluster`，Linux 为 `$XDG_CONFIG_HOME/CloudDesktop/cluster` 或 `~/.config/CloudDesktop/cluster`。关闭独立版窗口将停止内嵌服务。
2. 需要常驻时，使用 Linux 的 `cloudos-cluster-server` 及 `systemctl enable --now cloudos-cluster-server`。配置在 `/var/lib/cloudos-cluster/cluster.json`。桌面使用 `cluster-desktop -server https://<服务器>:9843` 连接，或者从连接设置切换。不要让两个服务使用同一端口或数据目录。
3. 本机联调默认 `http://127.0.0.1:9843`，其他机器不可直接访问。跨机部署请保留自动生成的三种随机令牌，设置 `listen` 为管理网卡地址及端口、`public_url` 为证书匹配的 HTTPS 地址、`cert_file` 和 `key_file` 为服务可读的证书链及密钥绝对路径，然后重启。客户端必须信任证书颁发方。仅在管理网络放行该端口。
4. `admin_token` 用于管理；`viewer_token` 只读；只给待注册的受信终端提供 `enrollment_token`。不要把整个配置发给终端。注册令牌可用于多台终端，完成一批部署后可手工替换为全新随机值并重启服务。既有终端凭据不变。
5. Windows 被管理机安装 Guestool，退出已运行的托盘程序，在管理员 PowerShell 执行 `& "$env:ProgramFiles\CloudOS\guestool\windows-service-install.ps1"`，确认服务注册成功。以管理员运行一次 Guestool Desktop，在「终端设置」填写地址和注册令牌，保存后退出高权限实例。以后用普通用户运行。安装程序不会默认开启远程电源操作。Linux 被管理机见[安装说明](../packaging/README.md)，无桌面的机器仅装服务，配置文件为 `/etc/guestool/agent.json`，仅限 root 读写。
6. 约每 5 秒上报一次。管理端「终端管理」可搜索、分组、重命名、移除、选择多个终端并确认操作。先下发一条通知，在终端「通知中心」和管理端「任务中心」核对结果。`success` 表示本地服务已收到，不保证用户已读。移除终端会撤销凭据。重新绑定前须由管理员备份旧配置并重置失效身份；勿复制其他机器的已注册配置。

## 能力与限制

- 服务端使用 SQLite WAL，终端令牌仅存摘要。心跳距今超过 20 秒标为离线。任务单批最多 512 个不同目标，普通任务有效期 5 分钟，交接任务 15 分钟。管理快照包含最近 512 条任务及 500 条审计记录。管理员身份为角色和来源地址，不是按个人账户登录。
- `notify`、`assist`、`wake`、`shutdown`、`reboot`、`cancel_shutdown`、`enter_cloudos`、`boot_system` 按当前系统能力派发，不接受远程脚本或任意磁盘操作。Guestool 本机历史保留最近 64 条，服务重启不恢复本机待确认协助；服务器保留已有回执。普通回执先重试再领取新任务，电源任务另外持久化最近 128 条防重复记录。
- 电源操作须先由本机管理员启用 `allow_power`。选中的终端均为支持 `fast_power` 的 CloudOS 时，确认后默认 3 秒执行关机或重启；取消勾选可改为 1–60 整分钟。旧版、Guestool 及混合选择保留分钟延时，从终端接受任务起算。Windows 定时关机可能强制关闭应用，请先保存工作。取消会请求系统取消当前电源计划。`scheduled` 只表示系统已接受；同一绑定的新启动会话在核验窗口内上线后，重启才显示为 `verified`，离线不等于关机成功。WOL 在管理服务所在网络发包，需硬件、固件及网络支持；`sent` 不表示已开机。
- 受管服务根据心跳的 `task_wait` 协商任务长轮询。已认证的终端使用 `GET /api/agent/tasks?boot_id=…&wait=1`，无任务时最多等待 5 秒，入队提交后只唤醒目标设备并重新校验身份和启动会话。等待期间不持有数据库连接。旧版未协商时仍按原有方式轮询。
- 远程协助使用现成的有人值守工具。Windows 对应快速助手，Linux 对应 `/usr/bin/rustdesk`，双方需要兼容的工具。接受仅打开本机程序，不自动传屏或授予键鼠控制。需在协助工具里核实对方并单独允许共享或控制；断开也在该工具中操作。Guestool 的「结束协助」仅记录回执。没有内置多屏视频墙、跨工具互通、无人值守控制或自动更新服务。
- Linux 原生 UI 默认使用 OpenGL，虚拟机可用 Mesa 软件 OpenGL。显式设置 `MYGO_GPU` 会覆盖默认值。桌面托盘取决于系统托盘支持，托盘不可用时会显示主窗口。

## 命令行和备份

`clusterctl` 使用 `CLUSTER_URL` 及 `CLUSTER_TOKEN`，也可给每条命令加 `-token-file <只含令牌的私有文件>`。不要把口令放进参数。示例：

```text
clusterctl status
clusterctl watch
clusterctl group -ids 1 -value 研发机房
clusterctl pair -ids 1 -os windows -instance win-lab -confirm
clusterctl enter_cloudos -ids 1,2 -confirm
clusterctl boot_system -ids 1,2 -alias office -mode restore -confirm
clusterctl cancel -job 42 -confirm
clusterctl acknowledge -job 43 -confirm
clusterctl notify -ids 1,2 -message 终端连接测试
clusterctl assist -ids 1 -message 请求协助
guestoolctl status
guestoolctl diagnostics
cluster-server -dir <管理服务目录> -backup <新文件.db>
```

`watch` 是已认证的 WebSocket 快照流，桌面也支持手工刷新和定时同步。备份通过 SQLite `VACUUM INTO` 生成，另行保管配置及证书。恢复前停服并备份当前整个目录，在新目录恢复 `fleet.db` 和配套配置，不混用旧 WAL。使用 `clusterctl help` 查看其他命令。

## 验收记录（2026-12-15）

- 1.3.0：Windows 和 Debian 运行解包的服务、Guestool 和命令行，验证恢复通用配置后复用外置身份（Windows 需管理员并设置 `FLEET_TEST_WINDOWS_PRIVATE=1`）。模拟 CloudOS 端验证双端预检、拒绝重复提交、按实例领取和回执；真实运行时在 Debian 隔离环境读取同传空闲状态。合成映像回环测试验证 P2P 和链式一发三收、断点续传和丢失回执补报。ISO 通过安装源、双引导记录、文件回读及 PXE 文件读取检查。未做新版冷启动、物理还原或跨机写盘。

- 1.2.0：Windows 和 Debian 解包后的服务及 CLI 实测通过，使用真实 Guestool 对接模拟 CloudOS 清单和领取请求，验证一次性配对、目标会话质询、通知、拒绝协助和服务重启。双向跨系统切换、混合电源与批量别名匹配为协议测试；未实测冷启动、还原后重连或同传后的身份隔离。ISO 已检查安装源、双引导记录、回读文件和校验和，未在目标机器覆盖安装。

- Windows 和 Debian 13 amd64：解包后运行真实服务、终端代理和两个 CLI；未绑定启动、本机配置、注册、硬件上报、分组、通知、拒绝协助、重启复用身份和审计记录通过。复测脚本 `tests/acceptance.py`，用 `FLEET_TEST_BIN` 指向四个程序的目录。只在隔离测试机运行；Windows 需管理员，Linux 需 root 和独立的临时 `/run` 挂载命名空间。
- Windows 到 Debian 的 HTTPS 跨机请求验证了管理员和只读权限、注册密钥不可读取管理信息。独立测试覆盖批量回滚、回执身份隔离、WebSocket、数据库备份、WOL 帧和电源去重；不以模拟结果替代实机关机或物理唤醒。
- 两套桌面均通过 MyGo 无头交互测试。Debian 测试机用独立 Xvfb 显示器实际运行发行版原生窗口，确认在线设备、负载和通知可见。Windows 检查了进程启动，未手工操作托盘或安装服务。未实测物理 WOL、真实关机重启、外部工具画面与键鼠会话、大规模压测和升级卸载。安装包尚未代码签名。

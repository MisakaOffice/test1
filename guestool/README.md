# Guestool：Windows 本地服务与受管代理

`clouddesktop/guestool` 包含两个独立的 Windows 本地服务和可选的 Windows/Linux 受管代理。三者分别部署，安装或卸载代理不改变本地服务。独立构建时保留仓库相对布局 `guestool/` 和 `shared/`，使用 Go 1.26、`GOWORK=off`。Guestool 与 CloudOS 核心互不引用，两个 `go.mod` 的本地 `replace` 都只指向 `clouddesktop/shared`，共用只读 VHDX 元数据解析、缓存路径和交接协议。

## Windows 本地服务

| SCM 服务名 | 入口与实现（相对本目录） | 用途 |
| --- | --- | --- |
| `CloudOSGuestRepair` | [cmd/cloudos-guest-repair](cmd/cloudos-guest-repair/README.md)、`internal/guestrepair` | Windows 本地自动修复 |
| `CloudOSDataMount` | [cmd/cloudos-datamount](cmd/cloudos-datamount/README.md)、`internal/datamount` | 按需挂载个人盘 |

迁移不改变 SCM 名称、协议或安装位置。两个服务都不是管理代理，不需要代理注册或管理凭据。从仓库根目录打包，替换占位符为全新目录：

```text
go -C guestool run ./cmd/build-windows-helpers -out <全新目录>
```

输出 `cloudos-guest-repair.exe`、`cloudos-datamount.exe`、`install.ps1`（仅安装修复服务）、`datamount.md`、`repair.md` 和 `SHA256SUMS`。打包不自动安装，不携带代理或凭据。CloudOS Live/staging 默认只从这组文件中取个人盘程序及说明；可直接从源码构建，也可将 `CLOUDOS_WINDOWS_HELPERS` 指向预制目录，见[介质构建说明](../cloudos/builder/README.md)。

## 受管代理构建与测试

代理与独立交付的 [Cluster](../cluster/README.md) 联用。在已启动的 Windows 或 Linux 内通过 `/api/agent` 注册、心跳、领取任务和回报结果，不管理启动链、系统盘或个人盘。`desktop/` 是独立 MyGo 模块，通过本机受限管道或 Unix 套接字访问服务；其托盘和界面退出不会停止服务。安装包、登录启动与服务配置见[打包说明](../packaging/README.md)。在 `guestool/` 目录按目标系统选择命令：

```text
go test -count=1 ./internal/agent ./cmd/guestool-windows ./cmd/guestool-linux ./cmd/guestool-sim
go build -o guestool-windows.exe ./cmd/guestool-windows
go build -o guestool-linux ./cmd/guestool-linux
```

`go run ./cmd/guestool-sim -server http://127.0.0.1:8080 -count 2` 仅用于隔离的开发服务器。模拟器会注册虚拟终端并发送模拟成功进度，不能连接生产服务器，不随终端服务安装。

## 配置与身份

新装服务使用 `packaging/agent.example.json` 对应的自动接入预设，最小配置为 `{"auto_join":true,"allow_power":false}`，不需要填写地址或令牌。仅允许管理员和服务账户读取配置，禁止普通用户修改配置或服务程序。

- 在受信任的局域网启动管理端和代理，在桌面「连接信息」查看发现与审批状态。管理员在管理端核对名称、MAC、系统和可选的 `instance_id` 后显式批准；多个不同指纹的管理端同时可见时不会任选一个。Guestool 不使用部署票据绕过审批。首次发现不等于已验证组织身份，请在可信网络完成首次接入。
- 首次请求前会将随机 `join_secret` 与实际网卡 MAC 保存到受限配置；等待批准或重启后复用，期间不发送心跳、不领取任务。批准后原子保存 `server_url`、`server_pin`、`terminal_id` 和 `terminal_token`，移除重试密钥，写入成功才开始心跳。不要复制等待中或已绑定的配置。
- 未预设 `instance_id` 时，若该 MAC 在 CloudOS 清单中有唯一对应系统，管理员可在审批时明确勾选该实例。代理校验回传值后与身份一并保存，首次及重启后的心跳均使用该实例。回传值非法或与本机显式配置不一致时拒绝绑定；旧版管理端未回传时保留原值（可为空）。审批不会开启电源或返回 CloudOS 的权限。
- 断线后自动重试，连接失败时只按原证书指纹寻找变更后的地址。无匹配、证书更换或凭据失效均不会切换管理端或重新注册。更换证书或管理端前先由管理员核实并撤销旧绑定，再重新配对。自动接入与 `allow_discovery` 应答开关相互独立。
- 已有手动配置不必变更。手动接入使用「终端设置 → 高级设置」填写地址和注册令牌，保存需要管理员权限；也可在停服后设置 `auto_join:false`、`server_url` 和 `enrollment_token`。非回环地址必须使用 HTTPS。外部 `state_dir` 身份模式仍使用独立的私有配对输入，不走自动接入，不因状态丢失自动注册。

- `agent_mode` 只能是 `guest`，可省略。每 5 秒发送 `online_guest` 和实际系统标识 `windows` 或 `linux`，心跳成功才领取任务。
- 手动模式（未开启 `auto_join`，未设置 `state_dir` 或为空）首次注册需 `enrollment_token`。没有任何凭据时服务只采集本机信息，等待管理员配置。多网卡可指定 `mac`，否则按可用地址和路由选网卡。`hostname` 默认取本机名，`name` 默认取 `hostname`，可选 `ip`。
- 旧模式注册完成后，代理把 `terminal_id`、`terminal_token` 和 MAC 原子写回受限配置并移除注册令牌。重启复用此身份，无效令牌不会触发匿名注册。同一服务已绑定时不要再填注册令牌。换服务器必须使用新注册令牌，不会转发旧身份。
- 不自动读取或迁移 `/etc/tci/cloudos-agent.json`。迁移时新建配置，人工确认服务器、终端名称与 MAC，去掉旧模式、分区、缓存和日志路径。原 CloudOS 身份须按 `guest` 重新注册，不沿用 CloudOS 令牌。不要把含令牌的配置写入 ISO、通用镜像或仓库。

## 1.3 可选：还原区外身份与电源回执

仅当管理员已经准备好**不会随系统还原的本地持久目录**时使用。每台机器的每个系统实例独占一个目录，必须在代理启动前就绪，不得使用镜像内目录、网络共享、用户可写的父目录或链接。代理不创建挂载点、不操作磁盘，也不能从路径自动证明该位置不受还原影响。缺少持久存储时不要启用此模式。

1. 通用 `agent.json` 示例：`{"server_url":"https://management.example.org","instance_id":"lab-01","state_dir":"/srv/guestool-state/lab-01","allow_power":false}`。Windows 使用独立持久卷上的本地绝对路径，例如 `"E:\\GuestoolState\\lab-01"`。使用规范路径，配置和状态目录分开。不要在配置中放配对码、终端凭据、设备编号或回执。启用后代理不写回此文件，桌面设置也不能配对、换绑或改变本地策略；管理员应在停服后维护策略。
2. Linux 使用 root 拥有的目录 `0700`、文件 `0600`，进程以 root 运行。Windows 使用本地固定 NTFS 卷，目录与文件所有者必须是 SYSTEM 或 Administrators，DACL 只授予这两者完全控制，目录权限继承到子文件，不继承其他主体授权。通用配置文件也须满足对应权限。拒绝符号链接、重解析点、硬链接文件和宽松权限。
3. 在空的私有目录手工置入唯一初始输入 `pair.json`：`{"server_url":"https://management.example.org","instance_id":"lab-01","mac":"02:00:00:00:00:01","enrollment_token":"替换为该实例的一次性配对码"}`。地址和实例必须与通用配置一致，地址末尾不要加 `/`，MAC 替换为本机真实受管网卡。配对码由 Cluster 管理员单独交付，不打入镜像，不写进命令行。此模式不自动迁移旧凭据。
4. 代理核对实际 MAC 后先独占创建 `binding.key` 和待确认记录，删除 `pair.json` 后才提交一次注册。成功后 `identity.json` 保存终端令牌、设备编号、服务地址、系统类型、实例、MAC、本机 SMBIOS UUID 摘要及最近 128 条电源防重复记录。Linux 从 DMI `product_uuid` 读取，Windows 读取 SMBIOS Type 1；缺失、全零或全 F 的 UUID 不可用。状态用本地密钥做完整性校验，**不是加密**。排程前先持久化未确认记录，写入失败不执行，重启遇到同任务 ID 只复用回执。
5. 联调先关闭电源和发现，在隔离测试机核对注册一次、私有输入消失、通用配置字节不变。仅还原系统配置并重启代理，应复用原终端 ID，不再注册。离线模拟回滚、错绑、配对中断和回执重放：在 `guestool/` 运行 `go test -count=1 -run '^TestExternal' ./internal/agent`，测试使用临时目录、内存 HTTP 和模拟电源，Windows 需管理员、Linux 需 root 才能运行权限用例。

状态文件或密钥丢失、权限变化、设备或服务不匹配、发现残留配对输入、配对中断时，停止使用该身份，不自动重注册。停服后核对 Cluster 的设备及未完成任务，撤销原绑定，隔离原目录并在全新受保护目录单独签发新码。不要删除标记后重用配对码。完整回滚整个私有目录、复制相同硬件 UUID 与 MAC 的虚拟机、管理员同时改写密钥和状态均不在本机检测能力内；持久目录不能与系统一起克隆或回滚。回滚通用配置也会回滚其策略，须独立核对电源和返回授权。

## 统一集控与返回 CloudOS

1. 先让本机 CloudOS 在 Cluster 完成登记并上报系统清单。管理员为这台设备的指定系统实例及操作系统签发一次性配对码。每个 Windows/Linux 实例单独配对，不复制其他系统的令牌。
2. 在该实例受保护的代理配置中填写 `instance_id`（CloudOS 清单中的本地系统 ID，不是名称、别名或设备编号）。旧模式在代理配置中填写 `enrollment_token`；外部状态模式只在私有 `pair.json` 中填写。使用与 CloudOS 登记一致的实际网卡 MAC。首次注册发送 `instance_id`、`current_system`（`windows` 或 `linux`），注册成功后用独立终端令牌替换配对码。留空 `instance_id` 保留旧版登记方式，不允许受控返回。
3. `allow_power` 授权电源操作，`allow_return` 授权返回 CloudOS，`cloudos_default_boot_confirmed` 单独记录本地管理员对默认启动项的确认。三个字段默认均为 `false`。只有管理员实际核实本机默认启动项能正常进入同一台已绑定的 CloudOS 后，才可在受保护的代理配置中将第三项设为 `true` 并重启代理。这是人工确认，不是自动检测。三项必须同时为 `true`，否则代理既不上报 `enter_cloudos` 能力，也不执行返回重启。旧配置缺少确认字段时同样拒绝。
4. 通过代理设置更换管理服务器时，代理会清除返回授权和启动项确认。启动项、绑定或设备变更时，应先清除确认，重新核验后再开启。代理不会修改 UEFI、引导项或启动盘。服务端负责核实目标 CloudOS 绑定及交接路由，发现结果不构成授权。

心跳携带 `instance_id`、`boot_id` 和 `capabilities`。Linux 使用内核启动 UUID，Windows 使用本次启动环境 GUID，重启代理不会生成新 ID。任务只用同次心跳的 `boot_id` 领取。交接质询 `handoff` 仅存内存，在同一启动会话的下一次心跳回显；更换绑定或启动会话时清除。读不到真实启动 ID 时不轮询任务。

**还原和克隆**：制作通用镜像前移除实际代理配置、令牌、配对码和电源回执，只保留未绑定的示例。代理按实际采集的 MAC 校验已登记的设备；网卡不符时拒绝继续使用原身份。换网卡、还原旧快照或克隆后，先停用旧身份、在 Cluster 撤销受影响的绑定，再从干净配置用新码配对。不要只修改 `mac` 或自动记录的 `device_mac` 绕过检查。相同 MAC 的克隆或回滚无法仅靠 MAC 识别，旧快照还可能回滚本机防重复记录，恢复前须核对管理端任务状态。

## 局域网主动发现

Guestool 默认不监听发现请求。管理员在受保护的代理配置中同时设置 `"allow_discovery": true` 和 `"discovery_interface": "以太网"`（Linux 示例：`"enp3s0"`），然后重启代理。填写系统中的实际接口名称，不是 IP 地址或网卡描述。关闭时将 `allow_discovery` 改回 `false` 并重启。此开关与注册、远程协助、电源授权无关，桌面设置不能开启它。

仅使用指定的已启用、支持组播且有唯一 IPv4 地址的接口。未填写名称时拒绝启用；接口不可用、存在多个 IPv4 地址或地址发生变化时不向其他接口回退，30 秒后重试。仅在受信任的局域网开启。服务不会主动广播；只对所选接口同子网的有效组播请求单播应答。每个来源 IP 每秒最多一次，全局间隔至少 100 毫秒。应答不足 64 字节，仅回显协议头、随机值和固定类型 `Guestool`，不发送主机名、设备编号、管理地址、令牌或其他配置。

调用 `clouddesktop/shared/discovery.Discover(ctx, ifaceIndex, prefix)` 时，`prefix` 要保留所选本机 IPv4 和实际前缀长度（例如 `192.0.2.17/24`，不能传掩码后的网段）。每次仅向 `239.255.68.36:45836/UDP` 发送一份 TTL 为 1 的 CloudOS distnet 查询，收集约 600 毫秒；不遍历地址或端口。返回 `[]Peer`，字段为 `Name`、`IP`、`Kind`。`CloudOS` 表示开启接收模式的设备，`Guestool` 的显示名固定为 `Guestool`，用来源 IP 区分。发现结果未经身份认证，不代表设备在线注册、已配对或已授权管理。

## 服务安装

- **Windows**：安装包将程序放在 `%ProgramFiles%\CloudOS\guestool`。以管理员权限执行随包的 `windows-service-install.ps1` 注册服务，默认配置 `%ProgramData%\TCI\Guestool\agent.json`，首次使用可由脚本创建未绑定配置。已有服务或配置不得覆盖。指定 `-ConfigPath` 时须事先创建受保护的文件。前台调试直接运行程序，不传 `-service`。
- **Linux**：安装程序到 `/usr/local/bin/guestool-linux`，复制 `packaging/guestool-linux.service` 到 `/etc/systemd/system/`，执行 `systemctl daemon-reload` 和 `systemctl enable --now guestool-linux`。以 root 首次启动时仅在默认 `/etc/guestool/agent.json` 缺失时创建自动接入预设（目录 root 所有、`0700`，文件 `0600`），不覆盖已有配置。自定义路径须先创建受保护的配置文件，再用 `systemctl edit guestool-linux` 在 `[Service]` 下设置 `Environment=CONFIG_PATH=/absolute/path/agent.json` 并重启服务。前台运行也支持 `CONFIG_PATH`。

## 任务回执

`notify` 表示已进入终端通知列表，不等于已读。`assist` 需用户决定；打开工具不代表已连接。`allow_power` 默认关闭，启用后允许延时关机、重启及取消。电源执行前记录任务 ID，重启后不重复执行结果不明的操作。进度回执遇到 HTTP 404 或 409 时丢弃该过期回执并继续；其他错误保留队列顺序重试。普通本机历史和协助等待队列仅保留在进程内。服务不下载、物化或导出映像。

`enter_cloudos` 另需通过上述绑定和返回策略检查。只接受 `{"delay_seconds":60}`，复用系统受控重启，成功排程只报告 `scheduled`，不报告切换成功。最终结果由 Cluster 核验新启动会话的上线及交接证据。

| 任务 | 拒绝原因 |
| --- | --- |
| `install_cloudos`、`capture_image`、`predownload_image`、`apply_system_template`、`restore_system`、`create_snapshot`、`restore_snapshot` | 映像与离线磁盘操作不属于系统内代理，`UNSUPPORTED_TASK` |
| `enter_cloudos` | 未绑定实例、设备不匹配或未获本机返回授权时拒绝；不会改写启动项 |
| `collect_logs`、`register_terminal` | 未实现对应任务执行器，`TASK_NOT_IMPLEMENTED`；启动注册不等于执行注册任务 |
| 未知任务或无法解析的载荷 | `UNSUPPORTED_TASK` 或 `INVALID_TASK_PAYLOAD` |

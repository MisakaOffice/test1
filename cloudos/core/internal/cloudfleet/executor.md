# CloudFleet 本机系统清单与启动

`Inventory(ctx)` 每次从本机读取清单，不缓存上次成功结果。`Boot(ctx, target)` 要求调用方传入清单中的准确 `InstanceID`、非空 `Revision` 以及 `restore` 或 `persist`。默认 `Alias` 为名称，服务层负责应用本机别名、检查别名冲突、配对、授权和任务去重；执行器不按别名搜索，不选择第一个系统或默认系统。

**`Boot` 返回 `nil` 只表示本机运行时确认已提交重启请求。** 调用方只能报告 `scheduled`，需要目标 Guestool 的独立上线证据才能确认启动成功。预检拒绝或导入实例明确返回 `p3-not-submitted` 时报告 `failed`。提交中断、修复启动、回执丢失或不符时报告 `uncertain`，须先在本机核对，不自动重试。任务执行前先持久化去重号和 `uncertain` 占位回执，取得确定结果后再替换，防止进程退出或最终写入失败导致重放。

## 本机命令范围

仅直接执行 `/usr/local/libexec/cloudos-runtime`，不运行 shell，不从网络或环境变量接收命令、文件路径或可执行程序。读取 `protocol: 1` 的 JSON 回执，验证命令、结果和实例身份。`maintenance` 操作参数使用标准输入 JSON，仅接受安装环境。清单和预检受调用方上下文以及单次 20 秒上限约束，完整提交由调用方控制期限。

| 来源 | 清单与预检 | 提交及限制 |
| --- | --- | --- |
| 工厂 Windows | `discover` 识别 `factory-native`，`desktop-status --system-id ID` 读取 `imageUpdates`、就绪和修复状态 | 只允许已核实的 `restore`。版本化 `keep` 显示为 `persist` 但禁止远程启动：`desktop-start` 会执行 `baseline-update` 创建草稿，已有草稿时会执行 `baseline-resume`。有维护、修复提示或缺少修订凭据时也不启动。 |
| 导入 Windows | `maintenance pool-inventory` 与 `pool-list` 核对目录、制品和 `defaultMode`。仅启动前调用 `pool-inspect` 核实固件、`pool-win-check` 预检 | `pool-win-start` 按本机已保存的 `restore` 或 `persist` 提交，旧清单缺失字段时视为 `restore`。预检、清单或最终工作盘检查不匹配则拒绝启动，管理端不能通过启动操作修改策略或丢弃更改。 |
| 导入 Linux | 仅 `linux-p3`，`pool-inventory` 与 `pool-p3-layers` 交叉验证默认模式、槽位和修订，`pool-p3-check` 必须返回 `checked` | `pool-p3-start` 传入 `source`、`instanceId`、`mode`。拒绝未合并工作层、修订冲突、草稿、未消费标记及需要恢复的事务。不提交草稿启动或指定其他槽位。 |

`maintenance status` 提供能力列表。导入实例使用原始 32 位小写十六进制 ID。`Revision` 是本机选择的槽位及可核实的发布修订，如 `V1 r7`。没有 V1 时一律显示 `V0`，包括 Linux 目录中原始版本为 `V0 r1` 且 `hasV1=false` 的实例。只有已发布 V1 后切回 V0 时才显示 `V0 rN`，数字表示发布历史头。旧版非工厂 `discover` 记录和无 P3 来源的 Linux 导入记录不能按上述接口安全启动，不推断其引导方式。

## 指纹与阻塞

- 只为 `desktop-status` 子进程设置 `CLOUDOS_FLEET_INVENTORY=1`。读取 `result.imageUpdates` 与 `pool-p3-layers` 的 `result` 中可选的 `lineageId`、`v0Sha256`、`contentSha256`。`desktop-start` 不带此开关，回执按原协议核对身份、就绪、模式、还原点、修订、发布记录及草稿状态，不要求回传指纹。
- 导入 Windows 的 `pool-inventory` 不带制品列表。若支持 `pool-list`，每轮按实例 ID 关联一次返回的 `systems[].artifacts`，校验 `v0` 的 `sha256` 与目录根盘一致，再按 `defaultSlot` 选取 `v0` 或 `v1`，绝不使用工作盘、文件名或修订推算。清单只用登记摘要和布局元数据，不重读大映像；`handoff-unverified` 可用于清单，启动前仍要求 `firmware-registered` 和一致的选中槽位摘要。
- 旧版缺失的指纹留空。任务中每个非空指纹必须与心跳清单和两轮启动前核验一致；空字段不免除本机阻塞检查。已知冲突、未合并工作层、草稿、无效摘要及引导缺失通过 `blocked_reason` 上报。清单整体无法核实时返回错误和 `nil`，不伪报空清单。

预检后重新读取清单并核对目标，进程内拒绝并发提交。现有 CLI 不接受原子修订条件，最后一次读取与提交之间仍存在本机其他操作改变状态的窗口；最终完整性和一次性交接由运行时自身检查。执行器不更改本机策略、不发布或丢弃草稿、不执行恢复、部署、删除或单独重启命令。支持清单开关的运行时只检查工厂修复交接记录是否存在，不消费该记录。`pool-win-check` 自身包含上次返回核对；目标繁忙或目录有未决事务时不进入预检。

仅运行模拟执行器测试：在 `cloudos/core` 目录执行 `go test -mod=readonly -run '^Test(Executor|Inventory|Frozen|Receipt|FleetBoot|FleetRequires)' ./internal/cloudfleet`。测试不调用真实运行时、网络或电源操作。

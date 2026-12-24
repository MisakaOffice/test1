# 同传准备与状态

调度层须先检查本机显式授权、安装态、会话归属、任务去重及配置覆盖后的唯一别名。仅在 `LANStatus(ctx)` 无错误且结果等于 `lanIdleSummary` 时考虑声明准备能力；空闲不代表网卡、映像或对端可用。`LANStatus` 只调用 `maintenance status` 和 `desktop-lan status`，不回传原始消息、网卡、地址、设备名、邀请、指纹或路径。

`PrepareLAN(ctx, role, target)` 的角色只能是 `sender` 或 `receiver`。两端各自传入**本机**已冻结的 `InstanceID`、`Alias`、`Mode`、`Revision`、`LineageID`、`V0SHA256`、`ContentSHA256`；接收方不能传入发送方修订代替当前修订。别名可能由本机配置覆盖，适配器不按别名查找实例。跨机比较由调度层完成。缺失指纹、回退到 V0 但仍有 V1 发布历史、草稿、冲突、来源不明或复核不符均拒绝。不能拿版本号、发布 ID、清单摘要或 TLS 指纹代替映像摘要。

- Windows 只允许唯一 `factory-native` 主桌面。原生 `enter` 没有 Windows 实例选择参数，不支持导入 Windows、空白首装或猜测默认目标。
- Linux 只允许已登记的 `linux-p3` 实例，原生 `linuxInstance` 必须是本机非零 32 位小写十六进制 ID。不支持 `new`。
- 两类来源均须由 `Inventory` 提供完整可信指纹。当前运行时只给出发布修订、发布 ID 或谱系而没有两项摘要时，实际准备会被拒绝。模拟正例使用显式注入的完整库存，不代表底包已支持。

空闲且只有一张可用的私网 IPv4 网卡时，按 `lancontrol.Parse` 校验后仅调用一次 `desktop-lan enter`，随即只读回查 `status`。运行时会启动本地同传后台并监听所选网卡，接收端可被发现；`inspecting` 仅表示异步核验中，不是传输成功。运行时没有原子修订条件，不能凭此准备回执授予发送或接收权限。

两次回执须匹配本机角色、Linux 实例及同一会话公钥指纹。准备阶段没有可信对端指纹；对端发现、完整来源和目标指纹比对、邀请、确认和后续操作仍须在本机完成。适配器不发送邀请、不接受、不授权、不登记、不写入映像、不取消、不清除、不退出。`errors.Is(err, ErrLANUncertain)` 表示已尝试进入但无法核实结果，调度层应记录 `uncertain` 并停止自动重试，交由本机核查。

在 `cloudos/core` 运行 `go test -mod=readonly -run '^TestLAN' ./internal/cloudfleet`。测试仅使用模拟 CLI，不启动同传后台。

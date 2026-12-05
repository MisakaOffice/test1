# 实机 Windows 接收端：离线启动与 GUI 还原探针

只用于已经获得放行的专属 disposable 接收机。工具不启动/关闭 VM，不操作 NIC、BCD、启动项或 GUI，也不执行还原。不因此解禁真实 V0，且不得在源 VM、E 持有的接收机或普通 Windows 上试跑。内部出错时非零退出，不发成功 COM1 记录。

## 输入和两阶段操作

1. 从独立可信流程保存四份原始 JSON：r2、r3 各一份 `landist_native_publish_evidence.py` 的已完成发布回放输出；**同一台接收机、同一次传输**的收端 `baseline-status` 已认证 r3 目录原始对象，以及生产签名/固定身份会话已经验证的 `DistributionReceipt` payload 对象。探针比较发布链、r2/r3 Windows 原始标记及 nonce、r3 与 r2 的继承、接收机目录的非草稿状态、回执的版本/发布及 V0/V1 摘要。`manifestSha256` 也纳入证据摘要，但 JSON 不是签名：不可人工拼写这些 JSON，须独立保留可信目录、TLS/回执的来源和安装证据。本工具不自行验签或访问 VM。
2. 使用接收机**已独立核实**的 SMBIOS UUID（小写 GUID），新建 32 位十六进制 run ID。若验收中有个人卷，事前在 QA 个人卷根目录预置 `CloudOS-Landist-QA-Personal-Sentinel.txt`（1–4096 字节），从可信准备记录带入挂载盘符、8 位小写 NTFS 卷序列号与 SHA-256；探针自身只读取该文件。确认并记录没有个人盘才用 `--personal none`。探针拒绝未申报的有盘符固定卷（最多允许一个产品外层 `WINCACHE`），不会自动挂载无盘符分区。若本该有个人盘但当前不可见，先修正只读哨兵的可读性再验收，不得改用 `none`。
3. 先退出同传，从宿主证明接收机 NIC 已断开并且只从它的已安装本地盘启动（无 PXE/安装介质、无源盘/克隆、无暂存镜像作启动介质）；两次启动均保持断网。不改真实控制面，只从产品 GUI 进行第一次普通启动，第二次选择**已接收的 r3 发布基线**走 GUI 的还原启动。每阶段使用新的 COM1 capture（115200，8N1），保留 GUI 选项、Windows 桌面和 VM 的时序证据；**不能**从删除测试文件、切换盘、回滚 VMware 快照或纯 Windows 重启代理 GUI 还原。

在宿主 Windows、仓库根目录执行，设置变量为已经核实的本轮实际文件/值；不要用示例假造证据：

```powershell
$probe = 'cloudos/tests/landist_receiver_restore.py'
$run = [guid]::NewGuid().ToString('N')
$evidence = @('--r2',$r2Json,'--r3',$r3Json,'--catalog',$receiverCatalogJson,
              '--receipt',$authenticatedReceiptJson,'--machine',$receiverSmbiosUuid,
              '--personal',$personalPolicy,'--run',$run)
# $personalPolicy = 'none' 或 'D:,卷序列号8位小写hex,哨兵SHA256'
python -B $probe first @evidence --out $newFirstMediaDir
python -B $probe restored @evidence --first-log $firstCom1 --out $newRestoredMediaDir
python -B $probe verify @evidence --first-log $firstCom1 --restored-log $restoredCom1
```

逐阶段执行，不是连跑三条命令：每次把生成的 `landist_receiver_restore.exe` / `landist_receiver_restore.plan` 放到标签严格为 `LANDIST_RESTORE` 的**只读 ISO** 根目录（例如 `mkisofs.exe -V LANDIST_RESTORE -J -r -o <新ISO> <本阶段目录>`；保留 ISO SHA-256）。从已登录的本地 Windows QA 管理员控制台运行光盘根目录的 EXE，不传参数；不用网络共享、Guest Tools 文件转运、启动自动执行或启用网络。在第一次成功记录后手动做完整 Windows 关机，再经 CloudOS GUI 执行还原启动，进入 Windows 后用第二张 ISO 运行。不要为了得到成功记录重跑首阶段：首阶段每次会在受限 LocalAppData 根创建另一个随机文件。第二阶段成功后也不需要探针删除任何文件。

## 判定及边界

- 两阶段均要求 QA 光盘、`CL-LTSC-1820` / `CloudLab1820`、LTSC 19044、目标 SMBIOS UUID、固定 NTFS 系统卷、无活跃非回环网卡、native VHD Windows 本地解锁 Explorer 桌面，以及当前 BCD 的 `device`、`osdevice` 都指向本地 `\CloudOS\Boot\active.vhdx`。不允许 alternate profile、跟随重解析点或从硬盘运行。识别不了当前 BCD 输出/无权限、WMI/COM1 不可用等都不算合格。
- 第一次逐字节只读验证 r2/r3 两个发布标记及（若配置）个人哨兵；唯一产品盘写入是 `CreateNew` 的 34 字节随机文件，同步后读回并把 token 带到 COM1。第二次在同一 Windows NTFS 卷、比第一次更晚的 Windows boot timestamp 再读校验发布标记与哨兵，**只查**指定随机文件是否明确报 `ERROR_FILE_NOT_FOUND`；不删除、不把权限不足或目录缺失当作消失。
- `verify` 只校验一对不同阶段且绑定相同 run/原始证据 SHA-256/UUID/r3 release/NTFS 卷/token 的探针记录。探针能证明上面这些来宾观察，不能独立证明 GUI 操作、物理网络持续断开、宿主没有换盘/覆写、个人盘其他字节不变、完整镜像收发、Secure Boot 或发布本身。需和主验收宿主/GUI 证据合并。相同 UUID 的 enrolled 克隆可能存在，因此只在报告明确绑定的接收机上挂载 ISO。
- 快速负测（不启动 VM）：`python -B -m unittest discover -s cloudos/tests -p 'landist_receiver_restore_test.py' -v`。Windows fixture 用 .NET Framework x64 编译并验证普通宿主拒绝，检查 current-loader 解析和已有临时文件不会被删；Python 测发布/回执/COM1 绑定的拒绝路径。编译或 fixture 通过**不等于实机首启或还原通过**。

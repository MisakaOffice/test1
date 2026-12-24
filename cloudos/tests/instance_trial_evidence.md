# Multios trial 离线证据

只读目标固定为 `E:/CloudOS-Multios-Trial-261208/trial.vmdk` 和 `E:/CloudOS-Stage2-QA/ltsc.vmdk`。不接受自选宿主磁盘路径。仅调用 `vmrun -T ws list` 查询状态，绝不启动、关闭或暂停 VM。锁、挂起、异常 inventory、非自包含稀疏 extent、未批准的父盘/CID 或活动 VHDX 日志都会导致失败。读盘期间 Windows 句柄只共享读权限。不会打开 Logo VM，不挂载，也不启动 QEMU、NBD 或 storage daemon。

在 Windows 仓库根目录运行。依赖本仓库 `.tmp/ltsc-fresh-1600/verify`、`.tmp/gui-native-audit/vendor`、已有 `vmrun.exe` 和 Windows `wevtutil.exe`。先正常关闭 trial，等待 trial 和 Stage2 目录均无锁；不要删除锁。读取较大的 active 时会完整顺序散列，只有末次关机检查也通过才向 stdout 输出 JSON。

```powershell
python -B cloudos/tests/instance_trial_evidence.py --factory-only
python -B cloudos/tests/instance_trial_evidence.py --instance-id <32位小写hex> --marker 'Users\Public\stage2-qa-marker.txt'
python -B -m unittest discover -s cloudos/tests -p test_instance_trial_evidence.py -v
```

如只有一个登记的 Windows 实例，可省略 `--instance-id`。`--marker` 可重复，路径相对于客户机 C 盘；默认的 Stage2 marker **可能来自父层**。输出含 P3 签名目录的 pool/instance ID、实例名、两份 active 文件实际大小/SHA-256/MFT 编号、各层 FileWriteGuid/DataWriteGuid/虚拟盘 ID、Windows 分区 ID、marker 缺失或其内容摘要，以及 System.evtx 全文件摘要和最近最多 40 条匹配的开关机事件（提供者、ID、记录号、UTC）。只对 TEMP 中的两份 EVTX 副本运行本地离线查询，正常退出或异常返回均清理副本，不载入客户机注册表。

**归因方法：**在导入部署后、首次启动实例前完整采一次，实例正常关机后用同一 ID、同一 marker 再采一次，对比两份报告。确认实例 leaf 出现变化且工厂 leaf 未变；用新出现的 marker、事件号和时间交叉验证。单份报告中已有的事件、同一个虚拟盘 ID 或从父层继承的 marker，均不能单独证明实例已启动。`--factory-only` 适用于导入前或没有可测实例时，不是实例已启动的证据。非零退出、缺 catalog、缺 active、未能解析事件等均不可当作验收成功。

**失败边界：**普通模式先读取 P3 的 `/var/lib/cloudos-imported-60184D56-1224-4004-8B00-182020261804/catalog.json`（ext4 路径区分大小写），验证签名、登记实例和资源，再核对 P4 pool binding；这些检查通过后才度量两份 active。若 catalog 是 `regf` 开头的注册表 hive（即使与 `/etc/tci/instance-boot/cold.bcd` 完全相同），它也不是签名目录。此处非零退出、stdout 不输出成功 JSON，不读取 P4、不散列 active、不推断实例 ID 或启动结果，不替换或修复文件。`--factory-only` 显式跳过整个实例预检，不能用作实例验收。

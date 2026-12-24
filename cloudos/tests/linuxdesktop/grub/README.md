# 单盘 x86-64 UEFI：一次 Linux 选择，然后返回

仅用于操作者准备的隔离 GPT 磁盘，Secure Boot 关闭，无安装介质或其它可启动盘。此目录的脚本只处理工作目录里的普通文件，不分区、挂载、注册 EFI、修改 BootOrder 或启动 VM。不要在宿主 ESP 上操作。

## 准备与落盘

以下命令从仓库根运行，`stage` 必须是新的本地输出目录。`assets` 复用产品构建从 Debian 介质提取的签名 GRUB，不安装软件；已生成的 firmware 不需要再运行 `assets`。输出中的 `BOOTX64.EFI` 是 GRUB 本体，不是 shim。SHA-256：`78313ff24688c8b2e1d4f4e1eff13236b2bd29b0f76ba749fd7fff4d305a1d94`。

```text
python cloudos/tests/linuxdesktop/grub/handoff.py assets
python cloudos/tests/linuxdesktop/grub/handoff.py render --request request.json --out stage
```

复制 `request.example.json` 为 `request.json`，替换示例数据：`Manifest.HostPARTUUID` 来自登记信息，`Pool.PARTUUID` 和 `Pool.FSUUID` 分别取现场同一 ext4 pool 分区的 GPT 分区 UUID 和文件系统 UUID。`Files` 要与盘内资源核对，不能用声明代替盘点。输出的菜单来自 `go run ./cmd/cloudos-linux-menu`，不是 Python 重写。可选 v1 需要同时列出其三个文件。

| 位置 | 需要的文件 |
| --- | --- |
| 单盘 FAT ESP `/EFI/BOOT/BOOTX64.EFI` | `.tmp/linux-desktops/firmware/esp/EFI/BOOT/BOOTX64.EFI`，由固件的 UEFI fallback 路径进入 |
| 同一 ESP `/EFI/BOOT/grub.cfg`、`/EFI/BOOT/grubenv` | `stage/grub.cfg` 和 `stage/grubenv`。env 是独立的 1024 字节普通文件，不在 ext4 pool、EFI 变量或 GRUB 内嵌镜像里 |
| 同一 ESP `/EFI/CloudOS/grub.cfg` | **真正的产品返回配置**。使用匹配本盘 CloudOS 根 UUID 的产品构建输出（`esp/EFI/CloudOS/grub.cfg`），加载对应根上的 `/boot/cloudos-gui/vmlinuz` 和 `initrd.img`。不应包含回跳本检查器的配置 |
| GPT ext4 pool | `/cloudos-linux/<instance>/v0/{kernel,initrd,root.ext4}`，可选同布局 v1；initrd 必须已包含 `boot=cloudos` 钩子和 helper |

使用干净的 QA ESP，避免 `/EFI/debian/grub.cfg`、`/EFI/debian/x86_64-efi/grub.cfg` 或 `/boot/grub/` 中的其它配置遮蔽 sibling 配置；不要带 Debian 安装盘的 `/.disk/info`。产品 GRUB 的内置搜索会先试 prefix 下的配置，再试 `$cmdpath/grub.cfg`。固件应从该盘默认路径启动，而不是已有 Boot#### 条目指向的另一份 GRUB。

没有 CloudOS 根时，在 `render` 时显式加 `--test-fallback /EFI/qa-return/check.cfg`，将本目录 `test-return.cfg` 放到 ESP 的这个路径。它只输出 `QA-TEST-RETURN-REACHED` 并停机，**不是 CloudOS，也不证明桌面启动**。可替换为自己可信的测试返回配置，不能指回选择器。

## 仅选择一次

关机、离线操作，只在第一次启动前将 `stage/armed.grubenv` 的完整内容写到测试 ESP 的 `/EFI/BOOT/grubenv`，同步并卸载。也可以对该文件显式执行 `grub-editenv <测试ESP>/EFI/BOOT/grubenv set next_entry=<stage/entry.json中的ID>`。不调用 `grub-reboot`，不写系统默认 grubenv，不修改 `GRUB_DEFAULT`。第二次启动不要重新复制或重建 env，也不要恢复快照。

默认 `qa-return` 指向真正的 CloudOS 配置（显式测试模式除外）。仅当 ID 与本次生成的 ID 相等，且 `save_env` 清空并 `load_env` 从同一 FAT 文件回读为空时，才定义并选中 Linux 菜单项。读失败、未知 ID、写失败、回读失败都只保留返回项。负测可在单独的只读磁盘副本上使用 armed env；预期直接返回、无 `QA-GRUB once`，不要用这份损坏或只读的副本做正向验证。

产品侧 `linuxboot.ArmOneShot(lockedEnv *os.File, entryID string) error` 与上面的离线 QA 落盘步骤独立。调用方必须确认文件属于登记的 CloudOS 专属存储、已预分配、菜单 ID 对应已核验的菜单，并持有排他锁；文件内容本身不能证明归属。只接受 1024 字节普通文件、GNU 签名、可选标准警告行、唯一且显式的 `next_entry=` 空值及 `#` 填充；不接收路径，也不初始化或接管通用/系统 grubenv。成功仅表示同一 FD 已原位写入、Sync 且整块回读一致。失败不得重启；写入开始后的失败不保证盘上仍为空，应保持隔离并核验，不能自动重试或假定已回滚。接口不部署文件、不触发重启、不修改 BootOrder、不接 UI。

## 验证两次独立启动

记录 COM1 115200 两份独立原始文本日志：第一次应有 `QA-GRUB once <ID>` 和对应内核的 `Kernel command line:`；重启同盘，第二次应有 `QA-GRUB fallback cloudos`（或 `test`），随后应有返回目标自身的证据。停机后**从实际 ESP 回读** `grubenv` 保存为 `after.env`，不是使用初始模板。运行：

```text
python cloudos/tests/linuxdesktop/grub/handoff.py verify --request request.json --first linux.log --second return.log --env after.env --kind test --return-witness QA-TEST-RETURN-REACHED
```

真实返回改用 `--kind cloudos` 和该轮真实桌面探针输出的唯一标记（应在第二次启动日志的 fallback 行之后；如产品未开串口，按时间顺序合并本轮桌面探针的取证记录）。仅有 GRUB 行不算成功；无探针不要报告桌面已启动。首次内核命令行只证明 Linux 内核接管，不能替代 helper/根文件系统/桌面功能验证。允许 OVMF console 与 serial 将同一 handoff 标记紧邻回显两遍；分开的事件、第三遍或混入另一目标仍然拒绝。该工具不启动 VM，无法代替现场两次启动。

# 单盘 Linux 桌面验收

这里测试原生 Linux 引导，不是在 CloudOS 中启动虚拟桌面。隔离机只有一个带 ESP 和 ext4 存储池的 GPT 硬盘；GRUB 装载所选实例自己的内核和 initramfs，Go helper 按宿主 PARTUUID 找到 `root.ext4`。还原模式的上层在内存中，不还原模式的上层在对应实例、对应槽的目录中。此夹具不包含生产目录签名、导入或 V1 更新事务。

1. 用 `debian/`、`ubuntu/` 中的构建方法准备官方发行版的真实图形环境。根、内核、initrd 放在 `.tmp/linux-desktops/<发行版>/`；先检查根文件系统已干净卸载。不要对正在运行的独立实例执行离线操作。
2. 在 `cloudos/core/` 设置 `GOWORK=off`，将 `./cmd/cloudos-linux-root` 和 `./cmd/cloudos-linux-shutdown` 交叉编译为 Linux/amd64 静态 ELF，存放于仓库根目录的 `.tmp/linux-desktops/assembly/`（分别命名为 `cloudos-root`、`cloudos-linux-shutdown`）。按 `grub/README.md` 准备现有产品 GRUB。Windows 侧需要 Python（`pyfatfs`）、Go、QEMU/OVMF 和既有构建缓存；VMware 测试另需 Workstation。设备仅指向本次新建的 QA 文件，不使用物理磁盘或现用虚拟机。
3. 仓库根目录运行 `python -B cloudos/tests/linuxdesktop/assemble.py <新试验名> debian ubuntu`。写入流程检查文件回读 SHA-256、只读 `e2fsck` 和退出标记；它不是桌面验收。如果分开准备，可在测试机完全停止后用 `--append` 添加另一发行版，已有资源不覆盖。
4. 运行 `python -B cloudos/tests/linuxdesktop/run_vmware.py <试验名> 0-debian-restore --select debian --mode restore`。依次按 `0:restore / 1:persist / 2:restore / 3:persist` 启动两个发行版，一次一台。`run_guest.py` 用网络禁用的 QEMU/OVMF 做独立固件对照。QA 给串口关闭自动登录，避免它抢占桌面探针的输出；这不改变根盘选择或挂载方式。
5. `verify_rounds.py <试验目录>` 检查八份独立串口日志：所选内核参数及实例、实际 OverlayFS、Xorg、窗口管理器及窗口、写入/重读标记和正常关机。然后 `audit_pool.py <试验名>` 使用只读 `dissect.extfs` 比对原始内核、initrd 和根盘摘要。记录真实截图及所有失败轮次，不用单测、GRUB 或桌面壁纸替代验收。
6. 不带 `--select` 的 `run_guest.py` 检查一次性选择已消费，默认回到本夹具内的 CloudOS **Live 安装界面**。它不验证安装版系统选单；生产九宫格的点击与重启返回、个人盘、V1 发布与回退及分发须另行取证。

## 正规安装版九宫格点击往返（独立 QEMU 子盘）

精简 Debian QA 根使用 LightDM、Openbox、普通用户 `desktop` 和标题为 `Debian Desktop QA` 的 xterm。在制作**新测试根**时可运行 `python -B cloudos/tests/linuxdesktop/debian/reboot_seed.py <全新目录>`。把输出 `probe` 以 0755 安装为 `/usr/local/sbin/cloudos-desktop-proof`，把 `proof.service` 安装为 `/etc/systemd/system/cloudos-desktop-proof.service` 并在新根启用。不要注入普通用户镜像或修改已发布的根。这个 QA 单元不占用 TTY，取得实际窗口与实例证据后安排独立定时器正常重启。原 Ubuntu 的四秒关机配方保持不变。

`grid_click.py` 只启动新的无网络 q35 子机，不连接现有 VM 或 QMP。操作者须先正常关机并**单独导出**正规安装盘（已有产品流程导入的 P3 实例）和同一安装已登记的私有 `installed-vars.fd` 到 `.tmp/linux-desktops/<fixture>/`。默认 `installed.raw`（512 字节扇区 GPT）、NVMe、无 USB。`--format qcow2|vmdk` 分别读取固定的 `installed.qcow2|installed.vmdk`，仅接受独立文件；拒绝 backing chain、外部数据文件、VMDK 分片或外部 extent。VMDK 应导出为内置描述符指向自身文件名的单文件镜像。`--usb` 只附加同目录 `usb.raw`，强制 raw、只读。不要提供设备、链接、现用盘、Live 或空白 VARS。Windows 驱动持有禁止写入/删除的读句柄直至退出；这不能替代操作者确认副本来源及停机状态。

在交互终端运行（示意，替换为现场真实 ID 和 PARTUUID）：

```text
python -B cloudos/tests/linuxdesktop/grid_click.py <fixture> <新试验名> <instance-id> <P3-PARTUUID> --slot v0 --mode restore --distro ubuntu --timeout 900
```

若原机登记的是 q35 内建 SATA 第 0 端口，追加 `--transport sata --format qcow2 --return-keys vt-cad`（VMDK 用 `--format vmdk`）。可选再加 `--usb`；不改变 BootOrder，不尝试修复不匹配的固件路径。试验目录必须不存在，仅新 qcow2 子盘和复制的 VARS 可写。

驱动创建新 qcow2 写层和私有 VARS，只启动一个无网络 QEMU 进程。人工打开各阶段 PNG，在终端输入**当前截图 SHA-256 和实际按钮的像素 x y**；未就绪输 `refresh`，不符输 `abort`。顺序为真实九宫格 P3 卡片 → 对照弹框实例 ID/模式 → 手动检查 → 确认已通过并点击重启。不得将失败提示、禁用按钮或其他实例当作通过。最终返回阶段只输入核对过的返回截图 SHA-256，不点击。每阶段最多 60 帧，整个试验单一截止时间（60..1800 秒）。

见到完整 `GRAPHICAL_SESSION_OK` 且实例、P3、槽、模式及 `verify_rounds` 图形证据匹配后，不等人工或截图。默认只发一次 CAD；`--return-keys vt-cad` 立即发 Ctrl+Alt+F2，等 250 ms 释放按键并给来宾切换 VT，再发一次 Ctrl+Alt+Delete。两者均为来宾键盘操作，不发送硬 reset，不保证来宾会重启。`after-guest-keys.png` 是按键后的画面，不是桌面成功证明。

`shutdown-observation.json` 按串口完整 `CLOUDOS_SHUTDOWN_CLEAN` 行区分 `poweroff`、`reboot`、`ambiguous`、`unobserved`（无可用标记）；它不是返回证明。只有同一子机上观察到干净 reboot、一次新的 QMP RESET、人工复核仍是当前安装版九宫格且同名 P3 卡可见，才生成 `click-result.json`。poweroff、超时、拒绝、返回画面不符均不重开子机、不判通过。保留串口、QMP 日志、启动参数及截图，不改 `ubuntu-final` 根或 4 秒关机探针。

额外返回对照：已有独立核实的 `installed-home/root.ext4`（来自既有发行介质中的安装版 P3）后，可用 `home_disk.py <已停机试验名> <新名称>` 创建写时复制的单盘视图，父文件不写入。一次性进入 Ubuntu，再使用同子盘及固件变量冷启动，不重写 ESP。产品自身的 GRUB 配置应启动其 P3。这能区分「进入安装版应用」「机器已登记」「九宫格已列出且可启动系统」三个结果；看到应用报告身份或存储池错误时，只报告第一项，绝不伪造登记。

# Linux 启动前置：只读证据不等于授权

在系统选单点击一次「启动系统」即开始预检，回执匹配后自动提交本次启动，不再弹出确认框。普通启动读取当前还原或不还原模式；只有从编辑菜单确认进入更新模式才使用草稿。预检超时、回执不匹配或需要恢复时停止，恢复完成也不自动重启。启动结果不明时禁止重复提交。

`pool-p3-check` 的只读预检核对所有发布文件的句柄、大小和回执格式，完整校验内核与 initrd 的 SHA-256，对各 `root.ext4` 仅读取 1 KiB 超级块检查文件系统状态，不证明根盘数据区完整。固件和启动选择器检查仍保留。后端预检预算 8 秒，界面 9.5 秒超时后允许重试，迟到的结果不能启用启动按钮。`pool-p3-start` 不受预检时限约束，提交前独立校验所有发布文件（含各根盘）：首次完整计算 SHA-256；结果匹配且读取期间文件身份未变时，在 P3 Linux 池 `.boot-verified`（root 0600，随机密钥 + 最多 64 条 HMAC）记录该文件。HMAC 绑定池身份、文件名、登记大小与摘要，以及 inode、大小、mtime、ctime；任何改写或替换都会改变 ctime，下次重新全量哈希。设备号不参与，因为 ntfs-3g 每次开机分配新的匿名设备号。记录缺失或损坏只会退回全量哈希。这与 Windows 的 `boot-verified.mac` 一样，改变了“无跨重启摘要缓存”的立场：能以 root 写 P3 的攻击者本就能改写回执本身。

U 盘导入和网络同传安装成功后，`factorynative.RememberImportedLinuxFiles` 在池锁内为刚经清单摘要校验的发布文件写入同样的记录（增量同传只记录 V1），因此导入后的第一次启动也不必全量哈希。写入失败只影响速度，不影响导入结果。

**standalone GUI/runtime 接入（待最终九宫格验收）：** 仅 `source=linux-p3` 的选中实例可显式请求 `pool-p3-check`。`checked` 只代表当次只读预检通过，不授权启动；切换实例或模式须重新检查。`pool-p3-start` 必须指定 `mode=restore|persist`，不复用预检结果。`ArmP3Start` 在 factory 独占锁内、读大文件前再查提交标记，独立执行一次完整校验。专属 env 独占且确认空闲后，首次写入前以 `O_EXCL` 创建 `/run/cloudos-p3-start.submitted`。只有 arm 成功（含同步、同 FD 回读、返回链复核）才执行 `/usr/bin/systemctl --no-block reboot`。明确的 `p3-not-submitted` 允许人工重新预检，不自动提交；已占用或结果不明时不可删除标记、回滚或重复提交。标记随正常开机的 `/run` 清空。`reboot-requested` 不证明已启动 Linux 或已返回桌面；不修改 BootOrder，不放行 P4 或预览卡。

本包不直接调用 Electron 或重启 API。`MenuEntry` 检查声明并渲染文本；`VerifyGUIReturnFiles` 检查一种产品介质的返回文件；`ArmOneShot` 是低层写入操作。三者均不单独建立启动授权。库存不完整、无法物理绑定或守卫失败时不能启动；缺少安装版 GUI 往返验收时不得宣告发布。

`pool-inspect` 在登记盘会话和 `Catalog.Inspect` 成功返回 Linux 行时，附带只读 `linuxInspection`（登记布局、实例三件套、返回证据）。独立导入路径要求已挂载的登记 P3/P4；工厂路径区分实际 P3 根与 Live。目录文件布局比对不含内容摘要。当前未取得绑定的 ext4 pool 或已认证的返回文件句柄，因此不会调用本包的返回校验或 env 写入；“查看信息”保留原始阻断并显示这些未检查项。盘或目录查询失败仍是错误，不伪造报告。

## 当前实现的边界

新 standalone 安装的 `pool-inventory` / `pool-list` 只在 `WithInstalledPool → WithLinuxPool` 的登记 P3 会话内调用 `linuxstore.List`。P3 行带 `source: "linux-p3"`；查看详情使用 `pool-inspect` 参数 `{"source":"linux-p3","instanceId":"<32位小写hex>"}` 调用 `linuxstore.Get`。未带来源的旧协议仍只寻址 P4；即使两处 ID 相同也不能替代。未登记的旧 P3 不贡献 Linux 行；损坏的登记、错误池身份、无效发布回执或复核失败不会发布部分 Linux 清单。清单摘要不是现场文件哈希检验或开机授权。

**standalone QA 交付：** 在同一版本的 `cloudos-client/` 中先执行 `npm run build`，再通过 `cloudos/builder/build-cloudos-staging.ps1` 或 `cloudos/builder/build-live-iso.sh` 制备独立的测试输入。确认 Live 安装端包含新版 `/usr/local/libexec/cloudos-install`，安装源包含新版 `/usr/local/libexec/cloudos-runtime` 和完整的 `/opt/tci/cloudos/admin-client/out/`（main/preload/renderer 配套）；保留已有 sudoers 约束，记录并在测试副本回读输入 SHA-256。需要在空白隔离盘新装、通过正式发布路径生成 Linux 记录后，再检查这两个只读接口和 GUI。旧 P4 standalone RAM harness 自行格式化和注入旧登记、没有完整桌面，只适合旧机兼容回归；不要给它手填 sidecar 当新装验收。`installed-home/root.ext4` 也不是已登记的四分区 standalone 盘。不能把仅替换工具计作端到端测试。

- `cloudos-client/src/app/SimpleDesktop.vue` 的导入实例可以查看检查结果，但实例详情的启动按钮禁用。`cloudos/core/cmd/cloudos-runtime/desktop_linux.go` 的主桌面启动控制器带有 reboot 回调，不能拿来充当 Linux 检查器。
- `systemcatalog.Catalog.Inspect` 汇总存储布局、活动和未完成事务；它不会产生 Linux 启动授权。`ImportWindowsBundle` 的 VHDX/BCD 记录和 `osType=linux` 字段都不能替代每槽 Linux 资源清单。
- `disklayout.ValidateInstalled` 的安装器布局为同盘 GPT：P1 ESP、P2 MSR、P3 CloudOS ext4、P4 WINCACHE NTFS。`WithInstalledPool` 的 Cache FD 是经核验的 P4，不是 Linux ext4 pool。不能新增一个未登记 P5、将 P4 当 ext4 或凭 P3 是 ext4 就把它认作实例 pool。产品未指定并物理核验 pool 时保持禁用。
- 安装器的 P1 `EFI/debian` 配置绑定 P1/P3 PARTUUID，并用版本化内核启动 P3；`gui-native-media/package.py:grub_config` 的 `EFI/CloudOS/grub.cfg` 则按 P3 **FS UUID** 加载固定的 `boot/cloudos-gui/{vmlinuz,initrd.img}`。不能互相推定，也不能把 QA 的 `EFI/BOOT` 或 test fallback 当作产品引导链。

## 返回文件核验接口

`VerifyGUIReturnFiles(manifest, configFD, kernelFD, initrdFD)` 只读核对 `gui-native-media` 的精确配置及两个非空普通文件的完整 SHA-256，不打开路径，不改变 FD 位置。`manifest` 取自**经独立认证的基础构建收据** (`rootFilesystemUuid`, `kernel.vmlinuz`, `kernel.initrd.img`)，不是用现场文件反算。更新包只有 `baseManifest` 引用时必须解析并核验对应基础包。其他部署格式返回“不支持”，不可用字符串包含或 QA 标记补足。

未来 runtime 必须在同一受控操作内完成以下独立检查，任何缺项都不能向 GUI 返回可启动状态：

1. 证实运行的是目标已安装桌面而非 Live/QA；读回注册盘 GPT、ESP/P3/pool 挂载与设备身份，排除重复 FS UUID；从固定挂载下无符号链接、无跨挂载地取得并固定 FD。
2. 将无待处理事务的已认证实例记录与真实 ext4 pool 对齐。验证实例 ID、请求槽/模式、所有已声明槽的三件套及可信大小/摘要，并验证 initrd/helper 的产品来源。
3. 证实当前固件实际使用的 loader、默认 GRUB 配置、专属 env 与经核验的产品返回项属于同一登记安装。文件核验不能证明当前 BootCurrent/BootOrder，也不能证明 GUI 已就绪。必须有绑定该安装、引导链和版本的实际返回 GUI 证据；变更后旧证据失效。
4. 仅在受信 runtime 持锁重新核验后才可申请 one-shot；单独的库存命令输出、用户请求 JSON、静态检查成功或上次缓存的 ready 状态都不是能力凭据。本包不部署选择器，不变更 BootOrder，不开放按钮。

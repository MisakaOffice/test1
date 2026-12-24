# 正式 Windows 单终端试点：WinPE 维护介质

交付一份可作为**独立 GPT 磁盘**接入的英语 x64 UEFI Microsoft ADK WinPE（例如 `WinPE-GPT.vhdx`），包含 `WinPE-WMI` 和 `WinPE-SecureStartup`。已有合规介质可直接按交付项核验，无需在测试宿主安装 ADK。普通 Windows 安装 ISO、实验 PE、光驱启动、PXE 和目标盘自己的 ESP 均不能替代它。

## 1. 在单独的制备机或虚拟机生成 WinPE

由获授权的操作员从 [Microsoft Learn：下载 Windows ADK](https://learn.microsoft.com/en-us/windows-hardware/get-started/adk-install) 获取适用且仍受支持的 **Deployment Tools** 和**同版本 WinPE Add-on**，核验 Microsoft 签名，按官方说明应用适用更新并人工接受许可。不要混用其它版本、语言或架构的 CAB。

从管理员 **Deployment and Imaging Tools Environment** 运行；使用新的工作目录，每条命令成功后再继续。`OC` 如有自定义安装路径则相应调整。按 [WinPE 可选组件参考](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/winpe-add-packages--optional-components-reference)：先 WMI，再 SecureStartup，每个组件先装语言中立包，再装 `en-us` 语言包。

```cmd
copype amd64 C:\WinPE_amd64
set "OC=%ProgramFiles(x86)%\Windows Kits\10\Assessment and Deployment Kit\Windows Preinstallation Environment\amd64\WinPE_OCs"
dism /Mount-Image /ImageFile:C:\WinPE_amd64\media\sources\boot.wim /Index:1 /MountDir:C:\WinPE_amd64\mount
dism /Image:C:\WinPE_amd64\mount /Add-Package /PackagePath:"%OC%\WinPE-WMI.cab"
dism /Image:C:\WinPE_amd64\mount /Add-Package /PackagePath:"%OC%\en-us\WinPE-WMI_en-us.cab"
dism /Image:C:\WinPE_amd64\mount /Add-Package /PackagePath:"%OC%\WinPE-SecureStartup.cab"
dism /Image:C:\WinPE_amd64\mount /Add-Package /PackagePath:"%OC%\en-us\WinPE-SecureStartup_en-us.cab"
dism /Image:C:\WinPE_amd64\mount /Get-Packages
dism /Image:C:\WinPE_amd64\mount /Get-Intl
dism /Unmount-Image /MountDir:C:\WinPE_amd64\mount /Commit
dism /Get-WimInfo /WimFile:C:\WinPE_amd64\media\sources\boot.wim /Index:1
```

提交前保存并核对四个包均为 `Installed`，默认 UI 语言为 `en-US`；提交后核对 WIM 为 `amd64`/`x64`、`en-US`，记录构建号。

## 2. 写入独立 GPT 维护盘，而非从 ISO 启动

按 [Microsoft 的 WinPE 启动介质说明](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/winpe-create-usb-bootable-drive) 匹配测试固件当前的 Secure Boot 信任和吊销状态。若需要且信任 Windows UEFI CA 2023，使用支持 `/bootex` 的 ADK 执行 `MakeWinPEMedia /ISO C:\WinPE_amd64 C:\WinPE_amd64\staging.iso /bootex`；仅当仍信任且未吊销 2011 CA 时才用该命令不带 `/bootex` 的形式。ISO **只用于制备时取文件**，不要用它启动测试台；不要为此降低 Secure Boot 策略。

仅在制备 VM 中，用 `diskpart` 创建从未存在的新文件：`create vdisk file="C:\WinPE_amd64\WinPE-GPT.vhdx" maximum=4096 type=expandable`。`select vdisk file="C:\WinPE_amd64\WinPE-GPT.vhdx"`、`attach vdisk` 后，用 `detail vdisk` 和 `detail disk` 确认当前焦点是该新建空白虚拟盘；不明确就停止。只对该盘执行：

```text
convert gpt
create partition efi
format quick fs=fat32 label=WINPE_MAINT
assign letter=M
```

在制备 VM 中只读挂载 `staging.iso`。例如核实源为该 ISO 的 `R:`、目标 `M:` 为新虚拟盘 ESP 后，用 `robocopy R:\ M:\ /E /R:0 /W:0` 复制完整文件树；退出码 `>= 8` 时停止。核对 `\EFI\BOOT\BOOTX64.EFI`、`\EFI\Microsoft\Boot\BCD`、`\Boot\boot.sdi` 和 `\sources\boot.wim` 已就位。卸载维护盘后再计算镜像哈希。不要在宿主、现有实验盘或目标 CloudOS 盘上执行制备命令。

## 3. 交付与真实启动读回

- 交付独立 GPT 维护镜像、Microsoft 来源链接、ADK/WinPE 版本、DISM 包与语言清单、最终镜像/`boot.wim`/EFI 引导文件 SHA-256，以及维护盘 GPT 磁盘 GUID、ESP 的 GPT 分区 GUID、分区号和起始/长度 LBA。哈希用于核对交付内容，不替代来源或签名核验。
- 只在独占测试台，将维护镜像作为第二块盘接入；用该测试台自己的固件选项，从维护 ESP 的 `\EFI\BOOT\BOOTX64.EFI` 启动。选项应具有明确的 `HD(...,GPT,...)` 节点。进入管理员 WinPE，从 System32 运行 `wpeutil UpdateBootInfo`，再查询 `HKLM\SYSTEM\CurrentControlSet\Control` 下的 `PEFirmwareType`、`PEBootType` 和 `PEBootRamdiskSourceDrive`。要求依次为 `0x2`（UEFI）、`Ramdisk:SourceIdentified` 和维护盘上的直接盘符；必要时只为已核实的维护源卷分配盘符并重跑 `wpeutil`。不能识别就停止，不编辑启动信息注册表来通过检查。
- 保留同一次启动的 `BootCurrent` 读回：从 WinPE 使用已启用 `SeSystemEnvironmentPrivilege` 的只读查询工具，通过 `GetFirmwareEnvironmentVariableW` 读取 `BootCurrent` 及其指向的 `Boot####`（EFI global GUID `{8be4df61-93ca-11d2-aa0d-00e098032b8c}`）。要求唯一的 GPT HD 节点的分区 GUID、分区号和 LBA 范围均匹配维护盘 ESP，RAM 来源卷也在同一块非目标 GPT 盘上。固件菜单标签、预先记录的 `BootOrder`、后续 Linux 启动的 `BootCurrent` 都不能代替本次 WinPE 读回。
- 按 [维护工具现有契约](README.md#commands-and-evidence) 保留真实 `register` dry-run 输出；它会独立进行上述固件/卷校验，但不打印原始 EFI 变量。验证目标 GUID 后才可在独占测试盘上显式 `--apply --confirm-disk`。保留工具实际生成的回执；介质交付、dry-run 或回执本身都不证明已完成 CloudOS → Windows → CloudOS。

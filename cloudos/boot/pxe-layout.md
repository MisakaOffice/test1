# CloudOS PXE

Cluster Desktop 1.1.0 直接读取 CloudOS Live ISO 的 `/live/vmlinuz`、`/live/initrd.img` 和 `/live/filesystem.squashfs`。已有 DHCP 继续分配地址；管理端只应答选定接口的直连 PXE 请求，不服务 DHCP 中继。UEFI x64 使用 iPXE，TFTP 只读引导，HTTP 9844 下发内核、initrd 和 Live 文件系统。见[管理端操作说明](../../cluster/README.md)。此模式无需在现有 DHCP 设置选项 66/67。

## External PXE service (alternative, not used by Cluster Desktop)

For network boot, configure an external PXE/TFTP service with this root directory layout:

```text
pxe/
├─ bootx64.efi
├─ grubx64.efi
├─ pxelinux.0
├─ grub.cfg
├─ cloudos-vmlinuz
├─ cloudos-initrd.img
└─ cloudos-installer.squashfs
```

Set DHCP Option 66 to the TFTP server address and Option 67 to the correct boot file for the client firmware.

- UEFI x64: `bootx64.efi`
- Legacy BIOS: `pxelinux.0`

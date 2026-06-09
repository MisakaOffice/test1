# PXE file layout

TCI Server should expose a PXE root directory with this layout:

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

School DHCP should point Option 66 to the TCI Server address and Option 67 to the correct boot file for the client firmware.

- UEFI x64: `bootx64.efi`
- Legacy BIOS: `pxelinux.0`

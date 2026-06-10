# Debian live-build plan

The first cloudos image should be based on Debian live-build.

Required package groups:

- network: `curl`, `iproute2`, `dnsutils`, `isc-dhcp-client`
- agent runtime: `jq`, `ca-certificates`
- boot selection UI: `whiptail`
- debug access: `openssh-server`, `sudo`
- storage: `parted`, `gdisk`, `dosfstools`, `ntfs-3g`, `e2fsprogs`
- boot repair: `grub-efi-amd64`, `grub-pc`, `efibootmgr`
- image tooling: `qemu-utils`
- diagnostics: `smartmontools`, `lshw`, `pciutils`, `usbutils`

Build output must stay under `cloudos/output/` and is ignored by Git.

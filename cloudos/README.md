# cloudos

`cloudos` is the resident Linux base system installed on student PCs.

The MVP uses cloudos to:

- register the terminal with TCI Server;
- keep terminal credentials;
- download and verify qcow2 images;
- materialize qcow2 images onto the local disk or a compatibility runtime partition;
- repair Windows 10 UEFI boot entries for the first validation path;
- keep diagnostics available when the guest OS cannot boot.

The first real validation target is Windows 10 UEFI. Legacy BIOS, Windows 11, and Ubuntu LTS are planned after the initial materialization path is proven.

## Phase 1: debuggable CloudOS skeleton

Phase 1 keeps destructive actions disabled by default. It is intended to validate the CloudOS control flow before running on expendable test hardware.

Expected runtime files:

- `/etc/tci/cloudos-agent.json`: copied from `agent/cloudos-agent.example.json` and filled with the terminal token.
- `/usr/local/bin/cloudos-agent.sh`: polls Server tasks and reports progress.
- `/usr/local/bin/download-image.sh`: downloads qcow2 versions into the local cache and verifies SHA256 when provided.
- `/usr/local/bin/materialize-disk-image.sh`: writes a whole-disk qcow2 image to a target disk after destructive opt-in.
- `/usr/local/bin/materialize-windows10-uefi.sh`: validates and dry-runs the Windows 10 UEFI partition materialization flow.
- `/etc/systemd/system/cloudos-agent.service`: starts the agent after networking.

SSH debug access is intentionally explicit:

```bash
export TCI_SSH_DEBUG_USER=tci-debug
export TCI_SSH_DEBUG_PASSWORD='change-this-before-use'
./scripts/enable-ssh-debug.sh
```

Production hardening must change the debug password, restrict source networks, and disable SSH when classroom deployment no longer needs it.

Materialization remains safe unless both conditions are true:

```bash
export DRY_RUN=0
export TCI_ALLOW_DESTRUCTIVE=1
```

The first real write test should use disposable test hardware with a known target disk and recoverable image.

## Local system import and boot selection

CloudOS keeps imported systems under `/tci/systems`. The firstboot menu is qemu-only: it lists qcow2 systems whose `materialization_mode` is `qemu` and launches the selected image directly with `qemu-system-x86_64`. It does not materialize images, repartition disks, write runtime partitions, or reboot into a written disk.

A qcow2 image can be registered as a local bootable system:

```bash
SOURCE_QCOW2=/tci/cache/windows10-office.qcow2 \
SYSTEM_ID=windows10-office \
SYSTEM_NAME='Windows 10 Office' \
OS_TYPE=windows10 \
BOOT_MODE=UEFI \
SET_CURRENT=1 \
./scripts/import-qcow2-system.sh
```

The import creates:

- `/tci/systems/<system-id>/image.qcow2`
- `/tci/systems/<system-id>/system.json`
- `/tci/systems/current` when `SET_CURRENT=1`

At CloudOS boot, `cloudos-boot-menu.sh` reads `/tci/systems`, filters to qemu systems, lets the operator select one with `whiptail` when multiple qemu systems exist, then launches the selected qcow2. Non-qemu systems are ignored in the menu. A non-interactive `SELECT_SYSTEM_ID` must also point to a qemu system or the script exits.

```bash
SYSTEMS_DIR=/tci/systems \
./scripts/cloudos-boot-menu.sh
```

For classroom demos or compatibility testing, an explicit qemu import looks like this:

```bash
SYSTEMS_DIR=/tci/systems \
SOURCE_QCOW2=/tci/cache/cirros.qcow2 \
SYSTEM_ID=cirros-qemu \
SYSTEM_NAME='CirrOS QEMU' \
OS_TYPE=cirros \
BOOT_MODE=UEFI \
MATERIALIZATION_MODE=qemu \
./scripts/import-qcow2-system.sh
```

Then boot or run the menu:

```bash
SYSTEMS_DIR=/tci/systems \
SELECT_SYSTEM_ID=cirros-qemu \
QEMU_MEMORY=256M \
QEMU_CPUS=1 \
./scripts/cloudos-boot-menu.sh
```

The launcher defaults to `QEMU_SNAPSHOT=1`, so guest writes do not modify the cached qcow2 file. This keeps SHA256 verification stable across repeated boots. Set `QEMU_SNAPSHOT=0` only when you intentionally want guest writes to persist into that local qcow2 copy, then refresh the image metadata afterward.

Windows 10/11 systems default to graphical output. If CloudOS is running on a text TTY without a desktop session, the launcher uses VNC and prints a connection hint such as `vncviewer 192.168.203.128:1`. Connect to TCP port `5901` from a VNC client to view the Windows screen. If a graphical session is available, set `QEMU_DISPLAY_MODE=gtk` to show the QEMU window locally.

Windows 10/11 systems also default to `QEMU_DISK_BUS=sata`, because many imported Windows qcow2 images do not have VirtIO storage drivers installed. Linux and CirrOS systems default to `QEMU_DISK_BUS=virtio`. You can override this per boot:

```bash
QEMU_DISK_BUS=virtio \
./scripts/cloudos-boot-menu.sh
```

Startup skips full image SHA256 verification by default because classroom Windows qcow2 files can be tens of GiB and are already checked during import. To force a full verification before launching QEMU:

```bash
IMAGE_VERIFY_SHA256=1 \
./scripts/cloudos-boot-menu.sh
```

When the QEMU guest exits, CloudOS defaults to powering off the host:

```bash
QEMU_EXIT_ACTION=poweroff
```

Use `QEMU_EXIT_ACTION=none` only for debugging or automated tests where the Debian/CloudOS host must remain online after the guest stops. `QEMU_EXIT_ACTION=reboot` is also supported.

The QEMU launcher supports three profiles:

- `QEMU_PROFILE=compat`: conservative emulation for maximum compatibility.
- `QEMU_PROFILE=kvm-virtio`: default profile; uses KVM when `/dev/kvm` is available, host CPU passthrough, q35, virtio disk, and virtio network.
- `QEMU_PROFILE=passthrough`: reserved experimental profile for future device-specific passthrough; it currently uses the same KVM/virtio base as `kvm-virtio`.

If `/dev/kvm` is not available, the launcher logs a warning and falls back to `compat` so nested VM tests can still boot.

For physical CloudOS hosts, CPUID follows the original machine when KVM is available because the launcher uses `-cpu host`. The launcher also defaults to `QEMU_SMBIOS_MODE=host`, reads DMI fields from `/sys/class/dmi/id`, and passes them to QEMU with `-smbios type=1` and `-smbios type=2`. This makes the guest see the host vendor/product/version/serial/UUID where Linux exposes those fields. To disable SMBIOS injection for troubleshooting:

```bash
QEMU_SMBIOS_MODE=none \
./scripts/cloudos-boot-menu.sh
```

Bridge networking uses a pre-created Linux bridge and tap device. The launcher does not create or rewire host networking:

```bash
SYSTEMS_DIR=/tci/systems \
SELECT_SYSTEM_ID=cirros-qemu \
QEMU_PROFILE=kvm-virtio \
QEMU_NET_MODE=bridge \
QEMU_BRIDGE_IF=br0 \
QEMU_TAP_IF=tap0 \
./scripts/cloudos-boot-menu.sh
```

USB passthrough is opt-in by vendor/product ID. Example:

```bash
SYSTEMS_DIR=/tci/systems \
SELECT_SYSTEM_ID=cirros-qemu \
QEMU_USB_DEVICES=046d:c534,0781:5567 \
./scripts/cloudos-boot-menu.sh
```

This is semi-passthrough only. It does not do VFIO, GPU passthrough, or PCI device ownership changes.

When the QEMU guest exits, CloudOS remains the base system. Rebooting the machine returns to CloudOS/Debian unless a separate disk materialization flow has been used.

The older materialization scripts remain in the repository as standalone experimental tools, but `cloudos-boot-menu.sh` no longer calls them.

## TCI UEFI boot control manifest

The first boot-control implementation uses a manifest plus generated `systemd-boot` or GRUB entries. This keeps the UEFI boot menu behavior testable before replacing it with a native `tci-bootx64.efi` binary.

The manifest path is:

```text
/tci/boot/manifest.json
```

An example is installed at:

```text
/etc/tci/boot-manifest.example.json
```

Initialize and inspect it:

```bash
tci-bootctl.sh init
tci-bootctl.sh list
tci-bootctl.sh next-target
```

The manifest records:

- `default_system`: the system selected when no operator choice is made
- `timeout_seconds`: boot menu timeout
- `cloudos_updater_efi_path`: fallback path when a system needs download, update, or repair
- `systems[].status`: `ready` or `needs_update`
- `systems[].efi_path`: UEFI chainload path for ready systems

After CloudOS downloads, verifies, and materializes a system, mark it ready and render transitional boot menu files:

```bash
tci-bootctl.sh mark-ready cirros
tci-bootctl.sh render-systemd-boot
tci-bootctl.sh render-grub
```

When the server publishes a newer image, mark that system for CloudOS update:

```bash
tci-bootctl.sh mark-needs-update cirros cirros-0.5.2-v2
```

For a ready system, `next-target` returns its `efi_path`. For a system that needs update, it returns `cloudos_updater_efi_path`. Native UEFI code can later use the same `manifest.json` decision model.

## Installer dry-run and staged install

`installer/install-cloudos.sh` is the first-stage installer. It prints the partition plan, renders the CloudOS agent config, installs runtime scripts, and enables the CloudOS agent service. It does not automate real partitioning in phase 1.

Dry-run on a target disk:

```bash
TARGET_DISK=/dev/sda \
SERVER_URL=http://192.168.1.10:8080 \
TERMINAL_TOKEN='replace-with-terminal-token' \
DRY_RUN=1 \
./installer/install-cloudos.sh
```

Stage files into a mounted root after manually preparing partitions:

```bash
TARGET_DISK=/dev/sda \
INSTALL_ROOT=/mnt/cloudos-root \
SERVER_URL=http://192.168.1.10:8080 \
TERMINAL_TOKEN='replace-with-terminal-token' \
RUNTIME_PARTITION=/dev/disk/by-label/TCI_RUNTIME \
EFI_PARTITION=/dev/disk/by-label/TCI_EFI \
SKIP_PARTITION=1 \
DRY_RUN=0 \
./installer/install-cloudos.sh
```

Enable SSH during install only with an explicit password:

```bash
SSH_ENABLED=1 \
TCI_SSH_DEBUG_USER=tci-debug \
TCI_SSH_DEBUG_PASSWORD='change-this-before-use' \
./installer/install-cloudos.sh
```

Destructive partitioning remains blocked unless `DRY_RUN=0` and `TCI_ALLOW_DESTRUCTIVE=1` are both set. Even then, phase 1 exits before automatic partitioning and instructs the operator to prepare partitions manually, then rerun with `SKIP_PARTITION=1`.

## Live ISO build

CloudOS can be packaged as a Debian live ISO with `live-build`. Build it on a Debian machine or VM with `live-build` and `rsync` installed:

```bash
sudo apt-get update
sudo apt-get install -y live-build rsync
./builder/build-live-iso.sh
```

The build script keeps generated files under `cloudos/build/` and writes the final ISO to:

```text
cloudos/output/cloudos-live-amd64.iso
```

The live ISO includes:

- CloudOS scripts in `/usr/local/bin`
- `/etc/tci/cloudos-agent.json` with placeholder server/token values
- `cloudos-agent.service`
- `cloudos-boot-menu.service`
- SSH server packages for debug access
- `qemu-utils`, `qemu-system-x86`, `ovmf`, `jq`, `whiptail`, partitioning tools, and diagnostics packages

The included firstboot menu is qemu-only. It does not write runtime system partitions and does not run post-materialize reboot or poweroff actions after the QEMU guest exits.

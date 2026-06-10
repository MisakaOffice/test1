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

CloudOS keeps imported systems under `/tci/systems`. A qcow2 image can be registered as a local bootable system without writing it to the runtime partition:

```bash
SOURCE_QCOW2=/tci/cache/windows10-office.qcow2 \
SYSTEM_ID=windows10-office \
SYSTEM_NAME='Windows 10 Office' \
OS_TYPE=windows10 \
BOOT_MODE=UEFI \
MATERIALIZATION_MODE=disk \
SET_CURRENT=1 \
./scripts/import-qcow2-system.sh
```

The import creates:

- `/tci/systems/<system-id>/image.qcow2`
- `/tci/systems/<system-id>/system.json`
- `/tci/systems/current` when `SET_CURRENT=1`

At CloudOS boot, `cloudos-boot-menu.sh` reads `/tci/systems`, lets the operator select a system with `whiptail` when multiple systems exist, then materializes the selected qcow2. The default `MATERIALIZATION_MODE=disk` treats the qcow2 as a whole-disk image, writes it to `TARGET_DISK`, and can reboot into the materialized system after a successful write. It still obeys the materialization safety gates:

```bash
SYSTEMS_DIR=/tci/systems \
TARGET_DISK=/dev/sda \
DRY_RUN=1 \
./scripts/cloudos-boot-menu.sh
```

To perform a real whole-disk write on expendable test hardware, both `DRY_RUN=0` and `TCI_ALLOW_DESTRUCTIVE=1` must be set. Without both values the script can select and validate a system but will not write the target disk.

To enter the materialized system automatically after writing:

```bash
SYSTEMS_DIR=/tci/systems \
TARGET_DISK=/dev/sda \
DRY_RUN=0 \
TCI_ALLOW_DESTRUCTIVE=1 \
POST_MATERIALIZE_ACTION=reboot \
./scripts/cloudos-boot-menu.sh
```

The `POST_MATERIALIZE_ACTION=reboot` path runs `sync` and then `systemctl reboot`. In `DRY_RUN=1`, the action is logged but skipped.

The older Windows 10 UEFI partition flow remains available by importing a system with `MATERIALIZATION_MODE=partition` and setting `RUNTIME_PARTITION` plus `EFI_PARTITION`.

For classroom demos or compatibility testing, a system can also be imported with `MATERIALIZATION_MODE=qemu`. In this mode CloudOS does not write the local disk. Selecting the system from the firstboot menu launches the qcow2 directly with `qemu-system-x86_64` on the CloudOS tty:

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
QEMU_SNAPSHOT=1 \
./scripts/cloudos-boot-menu.sh
```

When the QEMU guest exits, CloudOS remains the base system. Rebooting the machine returns to CloudOS/Debian unless a separate disk materialization flow has been used.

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

The included services still default to `DRY_RUN=1`; the ISO will not write a runtime system partition unless the operator explicitly changes the runtime environment and sets the destructive opt-in values.
`cloudos-boot-menu.service` is configured with `POST_MATERIALIZE_ACTION=reboot`, so once `DRY_RUN=0`, `TCI_ALLOW_DESTRUCTIVE=1`, and a valid `TARGET_DISK` are provided, a successful whole-disk materialization will reboot into the target system instead of leaving the machine in CloudOS.

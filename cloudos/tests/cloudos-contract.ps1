$ErrorActionPreference = "Stop"

$root = Resolve-Path (Join-Path $PSScriptRoot "..")

function Read-Text($relativePath) {
  Get-Content -Encoding UTF8 -Raw (Join-Path $root $relativePath)
}

function Assert-Contains($text, $needle, $message) {
  if (-not $text.Contains($needle)) {
    throw $message
  }
}

function Assert-NotContains($text, $needle, $message) {
  if ($text.Contains($needle)) {
    throw $message
  }
}

function Assert-PathExists($relativePath) {
  $path = Join-Path $root $relativePath
  if (-not (Test-Path $path)) {
    throw "Expected $relativePath to exist"
  }
}

$config = Get-Content -Encoding UTF8 -Raw (Join-Path $root "agent\cloudos-agent.example.json") | ConvertFrom-Json
foreach ($field in @("server_url", "terminal_id", "terminal_token", "agent_mode", "cache_dir", "log_dir", "runtime_partition", "efi_partition", "ssh_enabled", "ssh_debug_user")) {
  if (-not ($config.PSObject.Properties.Name -contains $field)) {
    throw "cloudos-agent.example.json missing field: $field"
  }
}

Assert-PathExists "scripts\cloudos-agent.sh"
Assert-PathExists "scripts\cloudos-firstboot-ui.sh"
Assert-PathExists "scripts\download-image.sh"
Assert-PathExists "scripts\enable-ssh-debug.sh"
Assert-PathExists "scripts\import-qcow2-system.sh"
Assert-PathExists "scripts\materialize-disk-image.sh"
Assert-PathExists "scripts\launch-qcow2-qemu.sh"
Assert-PathExists "scripts\cloudos-boot-menu.sh"
Assert-PathExists "scripts\tci-bootctl.sh"
Assert-PathExists "boot\manifest.example.json"
Assert-PathExists "systemd\cloudos-agent.service"
Assert-PathExists "systemd\cloudos-boot-menu.service"
Assert-PathExists "builder\build-live-iso.sh"
Assert-PathExists "builder\config\package-lists\tci-cloudos.list.chroot"
Assert-PathExists "builder\config\includes.chroot\usr\local\bin\cloudos-agent.sh"
Assert-PathExists "builder\config\includes.chroot\usr\local\bin\cloudos-firstboot-ui.sh"
Assert-PathExists "builder\config\includes.chroot\usr\local\bin\cloudos-boot-menu.sh"
Assert-PathExists "builder\config\includes.chroot\usr\local\bin\import-qcow2-system.sh"
Assert-PathExists "builder\config\includes.chroot\usr\local\bin\launch-qcow2-qemu.sh"
Assert-PathExists "builder\config\includes.chroot\usr\local\bin\tci-bootctl.sh"
Assert-PathExists "builder\config\includes.chroot\etc\systemd\system\cloudos-agent.service"
Assert-PathExists "builder\config\includes.chroot\etc\systemd\system\cloudos-boot-menu.service"
Assert-PathExists "builder\config\includes.chroot\etc\tci\cloudos-agent.json"
Assert-PathExists "builder\config\includes.chroot\etc\tci\boot-manifest.example.json"
Assert-PathExists "builder\config\hooks\live\0100-enable-tci-services.hook.chroot"

$agent = Read-Text "scripts\cloudos-agent.sh"
Assert-Contains $agent "poll_tasks" "cloudos-agent.sh must poll tasks"
Assert-Contains $agent "/api/agent/heartbeat" "cloudos-agent.sh must report heartbeat"
Assert-Contains $agent "restore_system" "cloudos-agent.sh must route restore_system tasks"
Assert-Contains $agent "predownload_image" "cloudos-agent.sh must route predownload_image tasks"

$firstbootUi = Read-Text "scripts\cloudos-firstboot-ui.sh"
Assert-Contains $firstbootUi 'TERM="${TERM:-linux}"' "firstboot UI must set a terminal type for whiptail"
Assert-Contains $firstbootUi "cloudos-boot-menu.sh" "firstboot UI must launch the boot menu"
Assert-Contains $firstbootUi "exec" "firstboot UI must replace itself with the boot menu"

$download = Read-Text "scripts\download-image.sh"
Assert-Contains $download "curl -fL" "download-image.sh must use curl with failure handling"
Assert-Contains $download "sha256sum -c" "download-image.sh must verify SHA256"
Assert-Contains $download "Range" "download-image.sh must preserve resumable download intent"

$ssh = Read-Text "scripts\enable-ssh-debug.sh"
Assert-Contains $ssh "openssh-server" "enable-ssh-debug.sh must install or enable openssh-server"
Assert-Contains $ssh "TCI_SSH_DEBUG_PASSWORD" "enable-ssh-debug.sh must require an explicit debug password"
Assert-Contains $ssh "PRODUCTION_HARDENING_REQUIRED" "enable-ssh-debug.sh must warn about production hardening"

$materialize = Read-Text "scripts\materialize-windows10-uefi.sh"
Assert-Contains $materialize 'DRY_RUN="${DRY_RUN:-1}"' "materialize script must default to DRY_RUN=1"
Assert-Contains $materialize 'TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"' "materialize script must require destructive opt-in"
Assert-Contains $materialize "refusing destructive write" "materialize script must refuse destructive writes without opt-in"
Assert-Contains $materialize "qemu-img convert -p -O raw" "materialize script must keep qemu-img raw conversion path"

$diskMaterialize = Read-Text "scripts\materialize-disk-image.sh"
Assert-Contains $diskMaterialize 'TARGET_DISK="${TARGET_DISK:-}"' "disk materialize script must require TARGET_DISK"
Assert-Contains $diskMaterialize 'DRY_RUN="${DRY_RUN:-1}"' "disk materialize script must default to DRY_RUN=1"
Assert-Contains $diskMaterialize 'TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"' "disk materialize script must require destructive opt-in"
Assert-Contains $diskMaterialize "qemu-img convert -p -O raw" "disk materialize script must convert qcow2 to raw disk"

$qemuLauncher = Read-Text "scripts\launch-qcow2-qemu.sh"
Assert-Contains $qemuLauncher 'IMAGE_PATH="${IMAGE_PATH:-}"' "qemu launcher must require IMAGE_PATH"
Assert-Contains $qemuLauncher 'BOOT_MODE="${BOOT_MODE:-Legacy}"' "qemu launcher must read BOOT_MODE"
Assert-Contains $qemuLauncher 'OS_TYPE="${OS_TYPE:-}"' "qemu launcher must read OS_TYPE"
Assert-Contains $qemuLauncher "QEMU_DISPLAY_MODE" "qemu launcher must support configurable display mode"
Assert-Contains $qemuLauncher "QEMU_VNC_DISPLAY" "qemu launcher must support VNC display for graphical guests"
Assert-Contains $qemuLauncher "-vnc" "qemu launcher must support VNC output"
Assert-Contains $qemuLauncher "windows10|windows11" "qemu launcher must default Windows guests to graphical display"
Assert-Contains $qemuLauncher 'QEMU_DISK_BUS="${QEMU_DISK_BUS:-}"' "qemu launcher must support configurable disk bus"
Assert-Contains $qemuLauncher 'QEMU_DISK_BUS="sata"' "qemu launcher must default Windows guests to SATA disk"
Assert-Contains $qemuLauncher 'QEMU_DISK_BUS="virtio"' "qemu launcher must default non-Windows guests to virtio disk"
Assert-Contains $qemuLauncher 'if=none,id=systemdisk' "qemu launcher must allow controller-specific disk attachment"
Assert-Contains $qemuLauncher "ich9-ahci" "qemu launcher must support AHCI/SATA disks for Windows images without virtio drivers"
Assert-Contains $qemuLauncher "virtio-blk-pci" "qemu launcher must keep virtio disk support for Linux/CirrOS images"
Assert-Contains $qemuLauncher 'QEMU_PROFILE="${QEMU_PROFILE:-kvm-virtio}"' "qemu launcher must default to kvm-virtio profile"
Assert-Contains $qemuLauncher 'QEMU_SNAPSHOT="${QEMU_SNAPSHOT:-1}"' "qemu launcher must default to snapshot mode so cached qcow2 files stay immutable"
Assert-Contains $qemuLauncher 'QEMU_SMBIOS_MODE="${QEMU_SMBIOS_MODE:-host}"' "qemu launcher must default to host SMBIOS mode"
Assert-Contains $qemuLauncher 'QEMU_EXIT_ACTION="${QEMU_EXIT_ACTION:-poweroff}"' "qemu launcher must power off CloudOS after guest exit by default"
Assert-Contains $qemuLauncher "run_exit_action" "qemu launcher must run a host exit action after qemu exits"
Assert-Contains $qemuLauncher "systemctl poweroff" "qemu launcher must support powering off CloudOS after guest shutdown"
Assert-Contains $qemuLauncher "host exit action skipped" "qemu launcher must skip host poweroff when qemu exits with an error"
Assert-NotContains $qemuLauncher "exec qemu-system-x86_64" "qemu launcher must wait for qemu before running exit action"
Assert-Contains $qemuLauncher "/sys/class/dmi/id" "qemu launcher must read host DMI data for SMBIOS"
Assert-Contains $qemuLauncher "-smbios" "qemu launcher must pass SMBIOS data to qemu"
Assert-Contains $qemuLauncher "type=1" "qemu launcher must set SMBIOS system information"
Assert-Contains $qemuLauncher "type=2" "qemu launcher must set SMBIOS baseboard information"
Assert-Contains $qemuLauncher "smbios mode:" "qemu launcher must report SMBIOS mode"
Assert-Contains $qemuLauncher "-enable-kvm" "qemu launcher must support KVM acceleration"
Assert-Contains $qemuLauncher "-cpu" "qemu launcher must support host CPU passthrough"
Assert-Contains $qemuLauncher "q35,accel=kvm" "qemu launcher must support q35 KVM machine mode"
Assert-Contains $qemuLauncher "QEMU_NET_MODE" "qemu launcher must support configurable network mode"
Assert-Contains $qemuLauncher "tap,id=n0,ifname=" "qemu launcher must support bridge/tap networking"
Assert-Contains $qemuLauncher "QEMU_BRIDGE_IF" "qemu launcher must support a configurable bridge interface"
Assert-Contains $qemuLauncher "QEMU_USB_DEVICES" "qemu launcher must support USB device passthrough"
Assert-Contains $qemuLauncher "qemu-xhci" "qemu launcher must add an xHCI USB controller"
Assert-Contains $qemuLauncher "usb-host" "qemu launcher must pass selected USB devices to the guest"
Assert-Contains $qemuLauncher "OVMF_CODE" "qemu launcher must support OVMF for UEFI images"
Assert-Contains $qemuLauncher "OVMF_VARS" "qemu launcher must support writable OVMF VARS for UEFI images"
Assert-Contains $qemuLauncher 'OVMF_VARS_PATH="$state_dir/OVMF_VARS.fd"' "qemu launcher must keep per-image writable OVMF VARS state"
Assert-Contains $qemuLauncher 'format=raw,file=$OVMF_VARS_PATH' "qemu launcher must attach writable OVMF VARS to QEMU"
Assert-Contains $qemuLauncher "qemu-system-x86_64" "qemu launcher must start qemu-system-x86_64"
Assert-Contains $qemuLauncher "-drive" "qemu launcher must boot the selected qcow2 as a disk"
Assert-Contains $qemuLauncher "format=qcow2" "qemu launcher must treat selected images as qcow2"
Assert-Contains $qemuLauncher "-nographic" "qemu launcher must run on the firstboot tty"

$importer = Read-Text "scripts\import-qcow2-system.sh"
Assert-Contains $importer 'SYSTEMS_DIR="${SYSTEMS_DIR:-/tci/systems}"' "importer must default to /tci/systems"
Assert-Contains $importer 'MATERIALIZATION_MODE="${MATERIALIZATION_MODE:-qemu}"' "importer must default to qemu mode"
Assert-Contains $importer "qemu-img info" "importer must inspect qcow2 metadata"
Assert-Contains $importer "sha256sum" "importer must calculate or verify sha256"
Assert-Contains $importer "system.json" "importer must write system metadata"
Assert-Contains $importer "materialization_mode" "importer must write materialization mode metadata"
Assert-Contains $importer "current" "importer must maintain a current system pointer"
Assert-Contains $importer "current-system" "importer must maintain a file-based current system pointer"

$bootMenu = Read-Text "scripts\cloudos-boot-menu.sh"
Assert-Contains $bootMenu 'SYSTEMS_DIR="${SYSTEMS_DIR:-/tci/systems}"' "boot menu must read local system directory"
Assert-Contains $bootMenu 'SELECT_SYSTEM_ID="${SELECT_SYSTEM_ID:-}"' "boot menu must allow non-interactive system selection"
Assert-Contains $bootMenu 'IMAGE_VERIFY_SHA256="${IMAGE_VERIFY_SHA256:-0}"' "boot menu must skip expensive image SHA256 verification by default"
Assert-Contains $bootMenu "materialization_mode" "boot menu must read materialization mode metadata"
Assert-Contains $bootMenu "list_qemu_system_ids" "boot menu must list only qemu systems"
Assert-Contains $bootMenu "qemu:*)" "boot menu must support qemu mode for direct qcow2 launch"
Assert-Contains $bootMenu "launch-qcow2-qemu.sh" "boot menu must launch qemu for qemu mode"
Assert-Contains $bootMenu 'BOOT_MODE="$boot_mode"' "boot menu must pass selected boot mode to qemu launcher"
Assert-Contains $bootMenu 'OS_TYPE="$os_type"' "boot menu must pass selected OS type to qemu launcher"
Assert-Contains $bootMenu "sha256 verification skipped" "boot menu must explain when startup checksum verification is skipped"
Assert-Contains $bootMenu "sha256 verification failed" "boot menu must explain checksum failures before launching qemu"
Assert-Contains $bootMenu "preferred_qemu_system" "boot menu fallback must choose only qemu systems"
Assert-NotContains $bootMenu "materialize-disk-image.sh" "boot menu must not call whole-disk materialization"
Assert-NotContains $bootMenu "materialize-windows10-uefi.sh" "boot menu must not call partition materialization"
Assert-NotContains $bootMenu "post_materialize" "boot menu must not run post-materialize actions in qemu-only mode"
Assert-NotContains $bootMenu "systemctl reboot" "boot menu must not reboot after qemu guest exits"
Assert-Contains $bootMenu "whiptail" "boot menu must support a boot selection UI"
Assert-Contains $bootMenu "select_system" "boot menu must expose selection function"
Assert-NotContains $bootMenu "DRY_RUN" "boot menu must not expose materialization dry-run flags"

$bootCtl = Read-Text "scripts\tci-bootctl.sh"
Assert-Contains $bootCtl 'MANIFEST_PATH="${MANIFEST_PATH:-/tci/boot/manifest.json}"' "tci-bootctl must default to /tci/boot/manifest.json"
Assert-Contains $bootCtl "render_systemd_boot" "tci-bootctl must render systemd-boot entries"
Assert-Contains $bootCtl "render_grub" "tci-bootctl must render GRUB menu entries"
Assert-Contains $bootCtl "mark_ready" "tci-bootctl must mark systems ready after materialization"
Assert-Contains $bootCtl "mark_needs_update" "tci-bootctl must mark systems needing CloudOS updates"
Assert-Contains $bootCtl "next_target" "tci-bootctl must decide whether to chainload a system or enter CloudOS updater"
Assert-Contains $bootCtl "cloudos_updater_efi_path" "tci-bootctl must keep a CloudOS updater EFI fallback path"

$manifestExample = Get-Content -Encoding UTF8 -Raw (Join-Path $root "boot\manifest.example.json") | ConvertFrom-Json
foreach ($field in @("schema_version", "default_system", "timeout_seconds", "cloudos_updater_efi_path", "systems")) {
  if (-not ($manifestExample.PSObject.Properties.Name -contains $field)) {
    throw "manifest.example.json missing field: $field"
  }
}

$installer = Read-Text "installer\install-cloudos.sh"
Assert-Contains $installer 'TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"' "installer must require destructive opt-in"
Assert-Contains $installer "render_agent_config" "installer must render cloudos-agent.json"
Assert-Contains $installer "render_boot_config" "installer must render boot menu environment"
Assert-Contains $installer "install_runtime_files" "installer must install runtime scripts and systemd unit"
Assert-Contains $installer "/etc/tci/cloudos-agent.json" "installer must target /etc/tci/cloudos-agent.json"
Assert-Contains $installer "/etc/default/tci-cloudos-boot" "installer must target boot menu environment file"
Assert-Contains $installer "target_path /usr/local/bin" "installer must target /usr/local/bin for runtime scripts"
Assert-Contains $installer '$bin_dir/cloudos-agent.sh' "installer must install cloudos-agent.sh"
Assert-Contains $installer '$bin_dir/cloudos-firstboot-ui.sh' "installer must install cloudos-firstboot-ui.sh"
Assert-Contains $installer '$bin_dir/import-qcow2-system.sh' "installer must install import-qcow2-system.sh"
Assert-Contains $installer '$bin_dir/materialize-disk-image.sh' "installer must install materialize-disk-image.sh"
Assert-Contains $installer '$bin_dir/launch-qcow2-qemu.sh' "installer must install launch-qcow2-qemu.sh"
Assert-Contains $installer '$bin_dir/tci-bootctl.sh' "installer must install tci-bootctl.sh"
Assert-Contains $installer '$bin_dir/cloudos-boot-menu.sh' "installer must install cloudos-boot-menu.sh"
Assert-Contains $installer "boot-manifest.example.json" "installer must install the boot manifest example"
Assert-Contains $installer "systemctl enable cloudos-agent.service" "installer must enable cloudos agent service"
Assert-Contains $installer "systemctl enable cloudos-boot-menu.service" "installer must enable cloudos boot menu service"
Assert-Contains $installer "enable-ssh-debug.sh" "installer must include SSH debug enablement path"
Assert-Contains $installer "refusing destructive partitioning" "installer must refuse partitioning without opt-in"

$readme = Read-Text "README.md"
Assert-Contains $readme "install-cloudos.sh" "README must document cloudos installer usage"
Assert-Contains $readme "SKIP_PARTITION=1" "README must document staged/manual partition install path"
Assert-Contains $readme "TCI_ALLOW_DESTRUCTIVE=1" "README must document destructive opt-in"
Assert-Contains $readme "import-qcow2-system.sh" "README must document qcow2 system import"
Assert-Contains $readme "cloudos-boot-menu.sh" "README must document boot menu"
Assert-Contains $readme "qemu-only" "README must document qemu-only boot menu behavior"
Assert-Contains $readme "tci-bootctl.sh" "README must document the TCI boot control utility"
Assert-Contains $readme "manifest.json" "README must document the boot manifest"
Assert-Contains $readme "systemd-boot" "README must document the systemd-boot transition path"
Assert-Contains $readme "GRUB" "README must document the GRUB transition path"
Assert-Contains $readme "build-live-iso.sh" "README must document live ISO build"

$packageList = Read-Text "builder\config\package-lists\tci-cloudos.list.chroot"
foreach ($package in @("curl", "jq", "openssh-server", "ovmf", "qemu-utils", "qemu-system-x86", "whiptail", "parted", "efibootmgr", "ntfs-3g")) {
  Assert-Contains $packageList $package "live ISO package list must include $package"
}
if ($packageList.Contains("grub-efi-amd64") -and $packageList.Contains("grub-pc")) {
  throw "live ISO package list must not install conflicting grub-efi-amd64 and grub-pc packages together"
}

$liveBuilder = Read-Text "builder\build-live-iso.sh"
Assert-Contains $liveBuilder "lb config" "build-live-iso.sh must configure live-build"
Assert-Contains $liveBuilder "lb build" "build-live-iso.sh must run live-build"
Assert-Contains $liveBuilder "cloudos/output" "build-live-iso.sh must keep output under cloudos/output"
Assert-Contains $liveBuilder "LB_MIRROR_BOOTSTRAP" "build-live-iso.sh must allow configurable Debian mirror"
Assert-Contains $liveBuilder "LB_ARCHIVE_AREAS" "build-live-iso.sh must allow non-free-firmware archive areas for hardware support"
Assert-Contains $liveBuilder "LB_MIRROR_SECURITY" "build-live-iso.sh must allow configurable Debian security mirror"
Assert-Contains $liveBuilder "launch-qcow2-qemu.sh" "build-live-iso.sh must include qemu launcher"

$serviceHook = Read-Text "builder\config\hooks\live\0100-enable-tci-services.hook.chroot"
Assert-Contains $serviceHook "systemctl enable cloudos-agent.service" "live hook must enable cloudos-agent.service"
Assert-Contains $serviceHook "systemctl enable cloudos-boot-menu.service" "live hook must enable cloudos-boot-menu.service"
Assert-Contains $serviceHook "systemctl enable ssh" "live hook must enable ssh service"

$bootMenuService = Read-Text "systemd\cloudos-boot-menu.service"
Assert-Contains $bootMenuService "EnvironmentFile=-/etc/default/tci-cloudos-boot" "boot menu service must load an override environment file"
Assert-NotContains $bootMenuService "POST_MATERIALIZE_ACTION" "boot menu service must not configure post-materialize actions"
Assert-Contains $bootMenuService "Conflicts=getty@tty1.service" "boot menu service must take over tty1 before login"
Assert-Contains $bootMenuService "TTYPath=/dev/tty1" "boot menu service must bind to tty1"
Assert-Contains $bootMenuService "StandardInput=tty-force" "boot menu service must force tty input for firstboot UI"
Assert-Contains $bootMenuService "cloudos-firstboot-ui.sh" "boot menu service must start the firstboot UI wrapper"

$installHook = Read-Text "builder\config\hooks\live\0100-install-tci-files.hook.chroot"
Assert-Contains $installHook "/tci/cache /tci/logs /tci/systems" "live hook must create TCI runtime directories"
Assert-Contains $installHook "chmod 0755" "live hook must make TCI scripts executable"

Write-Host "cloudos contract checks passed"

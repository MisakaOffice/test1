#!/usr/bin/env bash
set -euo pipefail

SERVER_URL="${SERVER_URL:-http://192.168.1.10:8080}"
TARGET_DISK="${TARGET_DISK:-}"
DRY_RUN="${DRY_RUN:-1}"
TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"
INSTALL_ROOT="${INSTALL_ROOT:-/}"
TERMINAL_ID="${TERMINAL_ID:-0}"
TERMINAL_TOKEN="${TERMINAL_TOKEN:-}"
AGENT_MODE="${AGENT_MODE:-cloudos}"
CACHE_DIR="${CACHE_DIR:-/tci/cache}"
LOG_DIR="${LOG_DIR:-/tci/logs}"
RUNTIME_PARTITION="${RUNTIME_PARTITION:-/dev/disk/by-label/TCI_RUNTIME}"
EFI_PARTITION="${EFI_PARTITION:-/dev/disk/by-label/TCI_EFI}"
SSH_ENABLED="${SSH_ENABLED:-1}"
TCI_SSH_DEBUG_USER="${TCI_SSH_DEBUG_USER:-tci-debug}"
TCI_SSH_DEBUG_PASSWORD="${TCI_SSH_DEBUG_PASSWORD:-}"
SKIP_PARTITION="${SKIP_PARTITION:-0}"
POST_MATERIALIZE_ACTION="${POST_MATERIALIZE_ACTION:-reboot}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLOUDOS_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

if [[ -z "$TARGET_DISK" ]]; then
  echo "TARGET_DISK is required, for example /dev/sda" >&2
  exit 2
fi

target_path() {
  local path="$1"
  if [[ "$INSTALL_ROOT" == "/" ]]; then
    echo "$path"
    return
  fi
  echo "${INSTALL_ROOT%/}$path"
}

run_or_echo() {
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "DRY-RUN: $*"
    return
  fi
  "$@"
}

plan_partitions() {
  echo "cloudos installer"
  echo "server: $SERVER_URL"
  echo "target disk: $TARGET_DISK"
  echo "dry run: $DRY_RUN"
  echo "destructive opt-in: $TCI_ALLOW_DESTRUCTIVE"
  echo "install root: $INSTALL_ROOT"

  if command -v lsblk >/dev/null 2>&1; then
    lsblk "$TARGET_DISK" || true
  else
    echo "lsblk not found; skipping disk inspection"
  fi

  cat <<PLAN
Partition plan:
1. EFI System Partition: 512MiB
2. BIOS boot partition: 2MiB when GPT+Legacy is required
3. cloudos root: 16GiB
4. image cache: remaining space minus runtime/log/recovery
5. runtime system partition: 120GiB
6. logs/data: 20GiB
7. recovery: 4GiB
PLAN
}

partition_disk() {
  if [[ "$SKIP_PARTITION" == "1" ]]; then
    echo "partitioning skipped by SKIP_PARTITION=1"
    return
  fi
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "dry run enabled; no partition changes were made"
    return
  fi
  if [[ "$TCI_ALLOW_DESTRUCTIVE" != "1" ]]; then
    echo "refusing destructive partitioning: set TCI_ALLOW_DESTRUCTIVE=1 to repartition $TARGET_DISK" >&2
    exit 3
  fi
  echo "real partitioning is intentionally not automated in phase 1" >&2
  echo "set SKIP_PARTITION=1 after manually preparing partitions to install runtime files" >&2
  exit 4
}

render_agent_config() {
  local config_dir config_path
  config_dir="$(target_path /etc/tci)"
  config_path="$(target_path /etc/tci/cloudos-agent.json)"
  run_or_echo mkdir -p "$config_dir"
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "DRY-RUN: render $config_path"
    return
  fi
  cat > "$config_path" <<JSON
{
  "server_url": "$SERVER_URL",
  "terminal_id": $TERMINAL_ID,
  "terminal_token": "$TERMINAL_TOKEN",
  "agent_mode": "$AGENT_MODE",
  "cache_dir": "$CACHE_DIR",
  "log_dir": "$LOG_DIR",
  "runtime_partition": "$RUNTIME_PARTITION",
  "efi_partition": "$EFI_PARTITION",
  "ssh_enabled": $([[ "$SSH_ENABLED" == "1" ]] && echo true || echo false),
  "ssh_debug_user": "$TCI_SSH_DEBUG_USER"
}
JSON
  chmod 0600 "$config_path"
}

render_boot_config() {
  local config_dir config_path
  config_dir="$(target_path /etc/default)"
  config_path="$(target_path /etc/default/tci-cloudos-boot)"
  run_or_echo mkdir -p "$config_dir"
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "DRY-RUN: render $config_path"
    return
  fi
  cat > "$config_path" <<ENV
SYSTEMS_DIR=/tci/systems
TARGET_DISK=$TARGET_DISK
DRY_RUN=$DRY_RUN
TCI_ALLOW_DESTRUCTIVE=$TCI_ALLOW_DESTRUCTIVE
POST_MATERIALIZE_ACTION=$POST_MATERIALIZE_ACTION
ENV
  chmod 0644 "$config_path"
}

install_runtime_files() {
  local bin_dir systemd_dir tci_dir
  bin_dir="$(target_path /usr/local/bin)"
  systemd_dir="$(target_path /etc/systemd/system)"
  tci_dir="$(target_path /etc/tci)"
  run_or_echo mkdir -p "$bin_dir" "$systemd_dir" "$tci_dir"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/cloudos-agent.sh" "$bin_dir/cloudos-agent.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/cloudos-firstboot-ui.sh" "$bin_dir/cloudos-firstboot-ui.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/download-image.sh" "$bin_dir/download-image.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/import-qcow2-system.sh" "$bin_dir/import-qcow2-system.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/cloudos-boot-menu.sh" "$bin_dir/cloudos-boot-menu.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/tci-bootctl.sh" "$bin_dir/tci-bootctl.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/materialize-disk-image.sh" "$bin_dir/materialize-disk-image.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/launch-qcow2-qemu.sh" "$bin_dir/launch-qcow2-qemu.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/materialize-windows10-uefi.sh" "$bin_dir/materialize-windows10-uefi.sh"
  run_or_echo install -m 0755 "$CLOUDOS_ROOT/scripts/enable-ssh-debug.sh" "$bin_dir/enable-ssh-debug.sh"
  run_or_echo install -m 0644 "$CLOUDOS_ROOT/boot/manifest.example.json" "$tci_dir/boot-manifest.example.json"
  run_or_echo install -m 0644 "$CLOUDOS_ROOT/systemd/cloudos-agent.service" "$systemd_dir/cloudos-agent.service"
  run_or_echo install -m 0644 "$CLOUDOS_ROOT/systemd/cloudos-boot-menu.service" "$systemd_dir/cloudos-boot-menu.service"
}

enable_services() {
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "DRY-RUN: systemctl enable cloudos-agent.service"
    if [[ "$SSH_ENABLED" == "1" ]]; then
      echo "DRY-RUN: enable-ssh-debug.sh"
    fi
    return
  fi
  if [[ "$INSTALL_ROOT" != "/" ]]; then
    echo "service enable skipped for staged install root: $INSTALL_ROOT"
    return
  fi
  systemctl daemon-reload
  systemctl enable cloudos-agent.service
  systemctl enable cloudos-boot-menu.service
  if [[ "$SSH_ENABLED" == "1" ]]; then
    if [[ -z "$TCI_SSH_DEBUG_PASSWORD" ]]; then
      echo "SSH_ENABLED=1 requires TCI_SSH_DEBUG_PASSWORD" >&2
      exit 2
    fi
    TCI_SSH_DEBUG_USER="$TCI_SSH_DEBUG_USER" TCI_SSH_DEBUG_PASSWORD="$TCI_SSH_DEBUG_PASSWORD" \
      /usr/local/bin/enable-ssh-debug.sh
  fi
}

main() {
  plan_partitions
  partition_disk
  render_agent_config
  render_boot_config
  install_runtime_files
  enable_services
  echo "cloudos installer completed"
}

main "$@"

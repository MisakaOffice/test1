#!/usr/bin/env bash
set -euo pipefail

SYSTEMS_DIR="${SYSTEMS_DIR:-/tci/systems}"
SELECT_SYSTEM_ID="${SELECT_SYSTEM_ID:-}"
TARGET_DISK="${TARGET_DISK:-}"
RUNTIME_PARTITION="${RUNTIME_PARTITION:-/dev/disk/by-label/TCI_RUNTIME}"
EFI_PARTITION="${EFI_PARTITION:-/dev/disk/by-label/TCI_EFI}"
DRY_RUN="${DRY_RUN:-1}"
TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"
DEFAULT_TIMEOUT="${DEFAULT_TIMEOUT:-10}"
POST_MATERIALIZE_ACTION="${POST_MATERIALIZE_ACTION:-none}"

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

list_system_ids() {
  find "$SYSTEMS_DIR" -mindepth 2 -maxdepth 2 -name system.json -printf '%h\n' 2>/dev/null |
    while read -r dir; do basename "$dir"; done |
    sort
}

system_value() {
  local metadata="$1"
  local filter="$2"
  jq -r "$filter // empty" "$metadata"
}

select_system() {
  if [[ -n "$SELECT_SYSTEM_ID" ]]; then
    if [[ ! -f "$SYSTEMS_DIR/$SELECT_SYSTEM_ID/system.json" ]]; then
      echo "selected system not found: $SELECT_SYSTEM_ID" >&2
      exit 2
    fi
    echo "$SELECT_SYSTEM_ID"
    return
  fi

  local ids=()
  local id
  while read -r id; do
    [[ -n "$id" ]] && ids+=("$id")
  done < <(list_system_ids)

  if [[ "${#ids[@]}" -eq 0 ]]; then
    echo "no imported systems found under $SYSTEMS_DIR" >&2
    exit 2
  fi

  if [[ "${#ids[@]}" -eq 1 ]]; then
    echo "${ids[0]}"
    return
  fi

  if command -v whiptail >/dev/null 2>&1; then
    local options=()
    for id in "${ids[@]}"; do
      local metadata name os_type
      metadata="$SYSTEMS_DIR/$id/system.json"
      name="$(system_value "$metadata" '.name')"
      os_type="$(system_value "$metadata" '.os_type')"
      options+=("$id" "$name ($os_type)")
    done
    whiptail --title "TCI CloudOS" --menu "Select system to boot" 20 76 10 "${options[@]}" 3>&1 1>&2 2>&3
    return
  fi

  if [[ -f "$SYSTEMS_DIR/current-system" ]]; then
    head -n 1 "$SYSTEMS_DIR/current-system"
    return
  fi

  if [[ -L "$SYSTEMS_DIR/current" ]]; then
    basename "$(readlink "$SYSTEMS_DIR/current")"
    return
  fi

  echo "${ids[0]}"
}

materialize_selected_system() {
  local system_id="$1"
  local metadata image_path os_type boot_mode materialization_mode sha256
  metadata="$SYSTEMS_DIR/$system_id/system.json"
  if [[ ! -f "$metadata" ]]; then
    echo "system metadata not found: $metadata" >&2
    exit 2
  fi

  image_path="$(system_value "$metadata" '.image_path')"
  os_type="$(system_value "$metadata" '.os_type')"
  boot_mode="$(system_value "$metadata" '.boot_mode')"
  materialization_mode="$(system_value "$metadata" '.materialization_mode')"
  sha256="$(system_value "$metadata" '.sha256')"
  if [[ -z "$materialization_mode" ]]; then
    materialization_mode="disk"
  fi

  if [[ ! -f "$image_path" ]]; then
    echo "system image not found: $image_path" >&2
    exit 2
  fi

  if [[ -n "$sha256" ]]; then
    printf '%s  %s\n' "$sha256" "$image_path" | sha256sum -c --status -
  fi

  case "$materialization_mode:$os_type:$boot_mode" in
    qemu:*)
      IMAGE_PATH="$image_path" \
      BOOT_MODE="$boot_mode" \
      "$script_dir/launch-qcow2-qemu.sh"
      ;;
    disk:*)
      IMAGE_PATH="$image_path" \
      TARGET_DISK="$TARGET_DISK" \
      DRY_RUN="$DRY_RUN" \
      TCI_ALLOW_DESTRUCTIVE="$TCI_ALLOW_DESTRUCTIVE" \
      "$script_dir/materialize-disk-image.sh"
      ;;
    partition:windows10:UEFI|partition:windows11:UEFI)
      IMAGE_PATH="$image_path" \
      TARGET_PARTITION="$RUNTIME_PARTITION" \
      EFI_PARTITION="$EFI_PARTITION" \
      DRY_RUN="$DRY_RUN" \
      TCI_ALLOW_DESTRUCTIVE="$TCI_ALLOW_DESTRUCTIVE" \
      "$script_dir/materialize-windows10-uefi.sh"
      ;;
    *)
      echo "unsupported system boot path: materialization_mode=$materialization_mode os_type=$os_type boot_mode=$boot_mode" >&2
      exit 4
      ;;
  esac
}

post_materialize() {
  local action="$1"
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "dry run enabled; post materialize action skipped: $action"
    return
  fi

  sync
  case "$action" in
    none|"")
      echo "post materialize action: none"
      ;;
    reboot)
      echo "post materialize action: reboot"
      systemctl reboot
      ;;
    poweroff)
      echo "post materialize action: poweroff"
      systemctl poweroff
      ;;
    *)
      echo "unsupported POST_MATERIALIZE_ACTION: $action" >&2
      exit 5
      ;;
  esac
}

main() {
  command -v jq >/dev/null 2>&1 || { echo "required command not found: jq" >&2; exit 2; }
  local selected
  selected="$(select_system)"
  echo "selected system: $selected"
  materialize_selected_system "$selected"
  local selected_metadata selected_mode
  selected_metadata="$SYSTEMS_DIR/$selected/system.json"
  selected_mode="$(system_value "$selected_metadata" '.materialization_mode')"
  if [[ "$selected_mode" == "qemu" ]]; then
    echo "qemu mode completed; post materialize action skipped"
    return
  fi
  post_materialize "$POST_MATERIALIZE_ACTION"
}

main "$@"

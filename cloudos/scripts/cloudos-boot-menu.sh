#!/usr/bin/env bash
set -euo pipefail

SYSTEMS_DIR="${SYSTEMS_DIR:-/tci/systems}"
SELECT_SYSTEM_ID="${SELECT_SYSTEM_ID:-}"
IMAGE_VERIFY_SHA256="${IMAGE_VERIFY_SHA256:-0}"
DEFAULT_TIMEOUT="${DEFAULT_TIMEOUT:-10}"

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

system_value() {
  local metadata="$1"
  local filter="$2"
  jq -r "$filter // empty" "$metadata"
}

list_qemu_system_ids() {
  find "$SYSTEMS_DIR" -mindepth 2 -maxdepth 2 -name system.json -printf '%h\n' 2>/dev/null |
    while read -r dir; do
      local metadata mode
      metadata="$dir/system.json"
      mode="$(system_value "$metadata" '.materialization_mode')"
      if [[ "$mode" == "qemu" ]]; then
        basename "$dir"
      fi
    done |
    sort
}

require_qemu_system() {
  local system_id="$1"
  local metadata mode
  metadata="$SYSTEMS_DIR/$system_id/system.json"
  if [[ ! -f "$metadata" ]]; then
    echo "selected system not found: $system_id" >&2
    exit 2
  fi
  mode="$(system_value "$metadata" '.materialization_mode')"
  if [[ "$mode" != "qemu" ]]; then
    echo "selected system is not qemu mode: $system_id ($mode)" >&2
    exit 4
  fi
}

is_qemu_system_id() {
  local candidate="$1"
  local id
  while read -r id; do
    if [[ "$id" == "$candidate" ]]; then
      return 0
    fi
  done < <(list_qemu_system_ids)
  return 1
}

preferred_qemu_system() {
  local id
  if [[ -f "$SYSTEMS_DIR/current-system" ]]; then
    id="$(head -n 1 "$SYSTEMS_DIR/current-system")"
    if is_qemu_system_id "$id"; then
      echo "$id"
      return
    fi
  fi

  if [[ -L "$SYSTEMS_DIR/current" ]]; then
    id="$(basename "$(readlink "$SYSTEMS_DIR/current")")"
    if is_qemu_system_id "$id"; then
      echo "$id"
      return
    fi
  fi

  list_qemu_system_ids | head -n 1
}

select_system() {
  if [[ -n "$SELECT_SYSTEM_ID" ]]; then
    require_qemu_system "$SELECT_SYSTEM_ID"
    echo "$SELECT_SYSTEM_ID"
    return
  fi

  local ids=()
  local id
  while read -r id; do
    [[ -n "$id" ]] && ids+=("$id")
  done < <(list_qemu_system_ids)

  if [[ "${#ids[@]}" -eq 0 ]]; then
    echo "no qemu systems found under $SYSTEMS_DIR" >&2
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

  preferred_qemu_system
}

launch_selected_system() {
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

  if [[ ! -f "$image_path" ]]; then
    echo "system image not found: $image_path" >&2
    exit 2
  fi

  if [[ -n "$sha256" ]]; then
    if [[ "$IMAGE_VERIFY_SHA256" == "1" ]]; then
      echo "verifying sha256: $image_path"
      if ! printf '%s  %s\n' "$sha256" "$image_path" | sha256sum -c --status -; then
        echo "sha256 verification failed: $image_path" >&2
        exit 3
      fi
    else
      echo "sha256 verification skipped: $image_path"
    fi
  fi

  case "$materialization_mode:$os_type:$boot_mode" in
    qemu:*)
      IMAGE_PATH="$image_path" \
      BOOT_MODE="$boot_mode" \
      OS_TYPE="$os_type" \
      "$script_dir/launch-qcow2-qemu.sh"
      ;;
    *)
      echo "unsupported qemu-only boot path: materialization_mode=$materialization_mode os_type=$os_type boot_mode=$boot_mode" >&2
      exit 4
      ;;
  esac
}

main() {
  command -v jq >/dev/null 2>&1 || { echo "required command not found: jq" >&2; exit 2; }
  local selected
  selected="$(select_system)"
  echo "selected system: $selected"
  launch_selected_system "$selected"
  echo "qemu mode completed"
}

main "$@"

#!/usr/bin/env bash
set -euo pipefail

MANIFEST_PATH="${MANIFEST_PATH:-/tci/boot/manifest.json}"
MANIFEST_EXAMPLE="${MANIFEST_EXAMPLE:-/etc/tci/boot-manifest.example.json}"
BOOT_OUTPUT_DIR="${BOOT_OUTPUT_DIR:-/tci/boot/generated}"

require_command() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "required command not found: $1" >&2
    exit 2
  fi
}

json_get() {
  jq -r "$1 // empty" "$MANIFEST_PATH"
}

ensure_manifest() {
  if [[ -f "$MANIFEST_PATH" ]]; then
    return
  fi
  if [[ ! -f "$MANIFEST_EXAMPLE" ]]; then
    echo "manifest not found: $MANIFEST_PATH and example not found: $MANIFEST_EXAMPLE" >&2
    exit 2
  fi
  mkdir -p "$(dirname "$MANIFEST_PATH")"
  cp -f "$MANIFEST_EXAMPLE" "$MANIFEST_PATH"
}

atomic_update_manifest() {
  local tmp
  tmp="$(mktemp "${MANIFEST_PATH}.tmp.XXXXXX")"
  jq "$@" "$MANIFEST_PATH" > "$tmp"
  mv -f "$tmp" "$MANIFEST_PATH"
}

init_manifest() {
  mkdir -p "$(dirname "$MANIFEST_PATH")"
  if [[ -f "$MANIFEST_EXAMPLE" ]]; then
    cp -f "$MANIFEST_EXAMPLE" "$MANIFEST_PATH"
  else
    cat > "$MANIFEST_PATH" <<'JSON'
{
  "schema_version": 1,
  "default_system": "",
  "timeout_seconds": 5,
  "cloudos_updater_efi_path": "\\EFI\\TCI\\cloudos-updater.efi",
  "systems": []
}
JSON
  fi
  echo "$MANIFEST_PATH"
}

list_systems() {
  ensure_manifest
  jq -r '.systems[] | [.id, .name, .status, .boot_type, (.image_version // "")] | @tsv' "$MANIFEST_PATH"
}

system_exists() {
  local system_id="$1"
  jq -e --arg id "$system_id" '.systems[] | select(.id == $id)' "$MANIFEST_PATH" >/dev/null
}

set_default() {
  local system_id="$1"
  ensure_manifest
  if ! system_exists "$system_id"; then
    echo "system not found: $system_id" >&2
    exit 2
  fi
  atomic_update_manifest --arg id "$system_id" '.default_system = $id'
  echo "$system_id"
}

mark_ready() {
  local system_id="$1"
  ensure_manifest
  if ! system_exists "$system_id"; then
    echo "system not found: $system_id" >&2
    exit 2
  fi
  atomic_update_manifest --arg id "$system_id" '(.systems[] | select(.id == $id) | .status) = "ready"'
  echo "$system_id ready"
}

mark_needs_update() {
  local system_id="$1"
  local image_version="${2:-}"
  ensure_manifest
  if ! system_exists "$system_id"; then
    echo "system not found: $system_id" >&2
    exit 2
  fi
  if [[ -n "$image_version" ]]; then
    atomic_update_manifest --arg id "$system_id" --arg version "$image_version" \
      '(.systems[] | select(.id == $id) | .status) = "needs_update" |
       (.systems[] | select(.id == $id) | .image_version) = $version'
  else
    atomic_update_manifest --arg id "$system_id" \
      '(.systems[] | select(.id == $id) | .status) = "needs_update"'
  fi
  echo "$system_id needs_update"
}

next_target() {
  local system_id="${1:-}"
  ensure_manifest
  if [[ -z "$system_id" ]]; then
    system_id="$(json_get '.default_system')"
  fi
  if [[ -z "$system_id" ]]; then
    jq -r '.cloudos_updater_efi_path' "$MANIFEST_PATH"
    return
  fi

  local row status efi_path updater_path
  row="$(jq -c --arg id "$system_id" '.systems[] | select(.id == $id)' "$MANIFEST_PATH")"
  if [[ -z "$row" ]]; then
    echo "system not found: $system_id" >&2
    exit 2
  fi
  status="$(jq -r '.status // "needs_update"' <<<"$row")"
  efi_path="$(jq -r '.efi_path // empty' <<<"$row")"
  updater_path="$(json_get '.cloudos_updater_efi_path')"

  if [[ "$status" == "ready" && -n "$efi_path" ]]; then
    echo "$efi_path"
    return
  fi
  echo "$updater_path"
}

efi_to_loader_path() {
  sed 's#\\#/#g; s#^/##' <<<"$1"
}

render_systemd_boot() {
  ensure_manifest
  mkdir -p "$BOOT_OUTPUT_DIR/systemd-boot"
  local loader_conf="$BOOT_OUTPUT_DIR/systemd-boot/loader.conf"
  local default_system timeout updater_path
  default_system="$(json_get '.default_system')"
  timeout="$(json_get '.timeout_seconds')"
  updater_path="$(json_get '.cloudos_updater_efi_path')"
  {
    echo "default tci-${default_system}.conf"
    echo "timeout ${timeout:-5}"
    echo "editor no"
  } > "$loader_conf"

  jq -c '.systems[]' "$MANIFEST_PATH" | while read -r system; do
    local id name status efi_path entry_path
    id="$(jq -r '.id' <<<"$system")"
    name="$(jq -r '.name' <<<"$system")"
    status="$(jq -r '.status // "needs_update"' <<<"$system")"
    efi_path="$(jq -r '.efi_path // empty' <<<"$system")"
    if [[ "$status" != "ready" || -z "$efi_path" ]]; then
      efi_path="$updater_path"
    fi
    entry_path="$BOOT_OUTPUT_DIR/systemd-boot/tci-$id.conf"
    {
      echo "title TCI - $name"
      echo "efi /$(efi_to_loader_path "$efi_path")"
    } > "$entry_path"
  done
  echo "$BOOT_OUTPUT_DIR/systemd-boot"
}

render_grub() {
  ensure_manifest
  mkdir -p "$BOOT_OUTPUT_DIR/grub"
  local grub_cfg="$BOOT_OUTPUT_DIR/grub/grub.cfg"
  local timeout updater_path
  timeout="$(json_get '.timeout_seconds')"
  updater_path="$(json_get '.cloudos_updater_efi_path')"
  {
    echo "set timeout=${timeout:-5}"
    jq -c '.systems[]' "$MANIFEST_PATH" | while read -r system; do
      local id name status efi_path
      id="$(jq -r '.id' <<<"$system")"
      name="$(jq -r '.name' <<<"$system")"
      status="$(jq -r '.status // "needs_update"' <<<"$system")"
      efi_path="$(jq -r '.efi_path // empty' <<<"$system")"
      if [[ "$status" != "ready" || -z "$efi_path" ]]; then
        efi_path="$updater_path"
      fi
      echo "menuentry 'TCI - $name' --id 'tci-$id' {"
      echo "  chainloader /$(efi_to_loader_path "$efi_path")"
      echo "}"
    done
  } > "$grub_cfg"
  echo "$grub_cfg"
}

usage() {
  cat <<USAGE
Usage: tci-bootctl.sh <command> [args]

Commands:
  init
  list
  set-default <system-id>
  mark-ready <system-id>
  mark-needs-update <system-id> [image-version]
  next-target [system-id]
  render-systemd-boot
  render-grub
USAGE
}

main() {
  require_command jq
  local command="${1:-}"
  case "$command" in
    init)
      init_manifest
      ;;
    list)
      list_systems
      ;;
    set-default)
      [[ $# -eq 2 ]] || { usage >&2; exit 2; }
      set_default "$2"
      ;;
    mark-ready)
      [[ $# -eq 2 ]] || { usage >&2; exit 2; }
      mark_ready "$2"
      ;;
    mark-needs-update)
      [[ $# -ge 2 && $# -le 3 ]] || { usage >&2; exit 2; }
      mark_needs_update "$2" "${3:-}"
      ;;
    next-target)
      [[ $# -le 2 ]] || { usage >&2; exit 2; }
      next_target "${2:-}"
      ;;
    render-systemd-boot)
      render_systemd_boot
      ;;
    render-grub)
      render_grub
      ;;
    ""|help|-h|--help)
      usage
      ;;
    *)
      echo "unknown command: $command" >&2
      usage >&2
      exit 2
      ;;
  esac
}

main "$@"

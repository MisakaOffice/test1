#!/usr/bin/env bash
set -euo pipefail

SYSTEMS_DIR="${SYSTEMS_DIR:-/tci/systems}"
SOURCE_QCOW2="${SOURCE_QCOW2:-}"
SYSTEM_ID="${SYSTEM_ID:-}"
SYSTEM_NAME="${SYSTEM_NAME:-}"
OS_TYPE="${OS_TYPE:-windows10}"
BOOT_MODE="${BOOT_MODE:-UEFI}"
MATERIALIZATION_MODE="${MATERIALIZATION_MODE:-disk}"
SHA256="${SHA256:-}"
SET_CURRENT="${SET_CURRENT:-1}"

if [[ -z "$SOURCE_QCOW2" ]]; then
  echo "SOURCE_QCOW2 is required" >&2
  exit 2
fi

if [[ ! -f "$SOURCE_QCOW2" ]]; then
  echo "source qcow2 not found: $SOURCE_QCOW2" >&2
  exit 2
fi

if [[ -z "$SYSTEM_ID" ]]; then
  base_name="$(basename "$SOURCE_QCOW2")"
  SYSTEM_ID="${base_name%.qcow2}"
fi

if [[ -z "$SYSTEM_NAME" ]]; then
  SYSTEM_NAME="$SYSTEM_ID"
fi

require_command() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "required command not found: $1" >&2
    exit 2
  fi
}

safe_id() {
  tr -cs 'A-Za-z0-9._-' '-' <<<"$1" | sed 's/^-//;s/-$//'
}

require_command qemu-img
require_command sha256sum

SYSTEM_ID="$(safe_id "$SYSTEM_ID")"
if [[ -z "$SYSTEM_ID" ]]; then
  echo "SYSTEM_ID resolves to an empty safe name" >&2
  exit 2
fi

target_dir="$SYSTEMS_DIR/$SYSTEM_ID"
target_image="$target_dir/image.qcow2"
metadata_path="$target_dir/system.json"

mkdir -p "$target_dir"

qemu-img info "$SOURCE_QCOW2" > "$target_dir/qemu-img-info.txt"

calculated_sha256="$(sha256sum "$SOURCE_QCOW2" | awk '{print $1}')"
if [[ -n "$SHA256" && "$SHA256" != "$calculated_sha256" ]]; then
  echo "sha256 mismatch: expected $SHA256 got $calculated_sha256" >&2
  exit 3
fi

cp -f "$SOURCE_QCOW2" "$target_image"

cat > "$metadata_path" <<JSON
{
  "id": "$SYSTEM_ID",
  "name": "$SYSTEM_NAME",
  "os_type": "$OS_TYPE",
  "boot_mode": "$BOOT_MODE",
  "materialization_mode": "$MATERIALIZATION_MODE",
  "image_path": "$target_image",
  "sha256": "$calculated_sha256",
  "imported_at": "$(date -Is)"
}
JSON

if [[ "$SET_CURRENT" == "1" ]]; then
  printf '%s\n' "$SYSTEM_ID" > "$SYSTEMS_DIR/current-system"
  ln -sfn "$SYSTEM_ID" "$SYSTEMS_DIR/current"
fi

echo "$metadata_path"

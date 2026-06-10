#!/usr/bin/env bash
set -euo pipefail

IMAGE_PATH="${IMAGE_PATH:-}"
TARGET_PARTITION="${TARGET_PARTITION:-}"
EFI_PARTITION="${EFI_PARTITION:-}"
DRY_RUN="${DRY_RUN:-1}"
TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"
LOG_DIR="${LOG_DIR:-/tci/logs}"

mkdir -p "$LOG_DIR"
LOG_FILE="$LOG_DIR/materialize-windows10-uefi.log"
exec > >(tee -a "$LOG_FILE") 2>&1

if [[ -z "$IMAGE_PATH" || -z "$TARGET_PARTITION" || -z "$EFI_PARTITION" ]]; then
  echo "IMAGE_PATH, TARGET_PARTITION, and EFI_PARTITION are required" >&2
  exit 2
fi

if [[ ! -f "$IMAGE_PATH" ]]; then
  echo "image file not found: $IMAGE_PATH" >&2
  exit 2
fi

if [[ ! -b "$TARGET_PARTITION" && "$DRY_RUN" != "1" ]]; then
  echo "target partition is not a block device: $TARGET_PARTITION" >&2
  exit 2
fi

if [[ ! -b "$EFI_PARTITION" && "$DRY_RUN" != "1" ]]; then
  echo "efi partition is not a block device: $EFI_PARTITION" >&2
  exit 2
fi

echo "materialize Windows 10 UEFI image"
echo "image: $IMAGE_PATH"
echo "target: $TARGET_PARTITION"
echo "efi: $EFI_PARTITION"
echo "dry run: $DRY_RUN"
echo "destructive opt-in: $TCI_ALLOW_DESTRUCTIVE"

sha256sum "$IMAGE_PATH"
qemu-img info "$IMAGE_PATH"

if [[ "$DRY_RUN" == "1" ]]; then
  echo "dry run enabled; no disk writes were made"
  exit 0
fi

if [[ "$TCI_ALLOW_DESTRUCTIVE" != "1" ]]; then
  echo "refusing destructive write: set TCI_ALLOW_DESTRUCTIVE=1 to write $TARGET_PARTITION" >&2
  exit 3
fi

qemu-img convert -p -O raw "$IMAGE_PATH" "$TARGET_PARTITION"

cat <<NEXT
Next boot repair phase:
- mount $TARGET_PARTITION to /mnt/windows
- mount $EFI_PARTITION to /mnt/efi
- run Windows BCD repair from recovery tooling or offline bcdboot-compatible workflow
NEXT

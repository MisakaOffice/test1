#!/usr/bin/env bash
set -euo pipefail

IMAGE_PATH="${IMAGE_PATH:-}"
TARGET_PARTITION="${TARGET_PARTITION:-}"
EFI_PARTITION="${EFI_PARTITION:-}"
DRY_RUN="${DRY_RUN:-1}"

if [[ -z "$IMAGE_PATH" || -z "$TARGET_PARTITION" || -z "$EFI_PARTITION" ]]; then
  echo "IMAGE_PATH, TARGET_PARTITION, and EFI_PARTITION are required" >&2
  exit 2
fi

echo "materialize Windows 10 UEFI image"
echo "image: $IMAGE_PATH"
echo "target: $TARGET_PARTITION"
echo "efi: $EFI_PARTITION"

sha256sum "$IMAGE_PATH"
qemu-img info "$IMAGE_PATH"

if [[ "$DRY_RUN" == "1" ]]; then
  echo "dry run enabled; no disk writes were made"
  exit 0
fi

qemu-img convert -p -O raw "$IMAGE_PATH" "$TARGET_PARTITION"

cat <<NEXT
Next boot repair phase:
- mount $TARGET_PARTITION to /mnt/windows
- mount $EFI_PARTITION to /mnt/efi
- run Windows BCD repair from recovery tooling or offline bcdboot-compatible workflow
NEXT

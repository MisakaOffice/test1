#!/usr/bin/env bash
set -euo pipefail

IMAGE_PATH="${IMAGE_PATH:-}"
TARGET_DISK="${TARGET_DISK:-}"
DRY_RUN="${DRY_RUN:-1}"
TCI_ALLOW_DESTRUCTIVE="${TCI_ALLOW_DESTRUCTIVE:-0}"
LOG_DIR="${LOG_DIR:-/tci/logs}"

mkdir -p "$LOG_DIR"
LOG_FILE="$LOG_DIR/materialize-disk-image.log"
exec > >(tee -a "$LOG_FILE") 2>&1

if [[ -z "$IMAGE_PATH" || -z "$TARGET_DISK" ]]; then
  echo "IMAGE_PATH and TARGET_DISK are required" >&2
  exit 2
fi

if [[ ! -f "$IMAGE_PATH" ]]; then
  echo "image file not found: $IMAGE_PATH" >&2
  exit 2
fi

if [[ ! -b "$TARGET_DISK" && "$DRY_RUN" != "1" ]]; then
  echo "target disk is not a block device: $TARGET_DISK" >&2
  exit 2
fi

echo "materialize whole disk image"
echo "image: $IMAGE_PATH"
echo "target disk: $TARGET_DISK"
echo "dry run: $DRY_RUN"
echo "destructive opt-in: $TCI_ALLOW_DESTRUCTIVE"

sha256sum "$IMAGE_PATH"
qemu-img info "$IMAGE_PATH"

if [[ "$DRY_RUN" == "1" ]]; then
  echo "dry run enabled; no disk writes were made"
  exit 0
fi

if [[ "$TCI_ALLOW_DESTRUCTIVE" != "1" ]]; then
  echo "refusing destructive write: set TCI_ALLOW_DESTRUCTIVE=1 to write $TARGET_DISK" >&2
  exit 3
fi

qemu-img convert -p -O raw "$IMAGE_PATH" "$TARGET_DISK"
sync
echo "whole disk image materialized to $TARGET_DISK"

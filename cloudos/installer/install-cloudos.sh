#!/usr/bin/env bash
set -euo pipefail

SERVER_URL="${SERVER_URL:-http://192.168.1.10:8080}"
TARGET_DISK="${TARGET_DISK:-}"
DRY_RUN="${DRY_RUN:-1}"

if [[ -z "$TARGET_DISK" ]]; then
  echo "TARGET_DISK is required, for example /dev/sda" >&2
  exit 2
fi

echo "cloudos installer"
echo "server: $SERVER_URL"
echo "target disk: $TARGET_DISK"
echo "dry run: $DRY_RUN"

lsblk "$TARGET_DISK"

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

if [[ "$DRY_RUN" == "1" ]]; then
  echo "dry run enabled; no partition changes were made"
  exit 0
fi

echo "real partitioning is intentionally gated for the next implementation phase" >&2
exit 3

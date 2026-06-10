#!/usr/bin/env bash
set -euo pipefail

export TERM="${TERM:-linux}"
BOOT_MENU="${BOOT_MENU:-/usr/local/bin/cloudos-boot-menu.sh}"

if command -v clear >/dev/null 2>&1; then
  clear || true
fi

cat <<BANNER
TCI CloudOS
===========

Loading system selection...

BANNER

if [[ ! -x "$BOOT_MENU" ]]; then
  echo "boot menu not found or not executable: $BOOT_MENU" >&2
  exit 2
fi

exec "$BOOT_MENU"

#!/usr/bin/env bash
set -euo pipefail

OUT_DIR="${OUT_DIR:-/tci/logs}"
mkdir -p "$OUT_DIR"

{
  date -Is
  uname -a
  ip addr
  lsblk -f
  lspci || true
  lsusb || true
} > "$OUT_DIR/cloudos-diagnostics.txt"

echo "$OUT_DIR/cloudos-diagnostics.txt"

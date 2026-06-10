#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLOUDOS_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
# Build artifacts stay under cloudos/output via CLOUDOS_ROOT/output.
OUTPUT_DIR="$CLOUDOS_ROOT/output"
BUILD_DIR="$CLOUDOS_ROOT/build/live-build"
CONFIG_SRC="$SCRIPT_DIR/config"
INCLUDES_DIR="$CONFIG_SRC/includes.chroot"
LB_MIRROR_BOOTSTRAP="${LB_MIRROR_BOOTSTRAP:-http://mirrors.tuna.tsinghua.edu.cn/debian/}"
LB_MIRROR_CHROOT="${LB_MIRROR_CHROOT:-$LB_MIRROR_BOOTSTRAP}"
LB_MIRROR_BINARY="${LB_MIRROR_BINARY:-$LB_MIRROR_BOOTSTRAP}"
LB_MIRROR_SECURITY="${LB_MIRROR_SECURITY:-http://mirrors.tuna.tsinghua.edu.cn/debian-security/}"
LB_ARCHIVE_AREAS="${LB_ARCHIVE_AREAS:-main contrib non-free-firmware non-free}"

if ! command -v lb >/dev/null 2>&1; then
  echo "live-build command 'lb' not found. Install live-build on Debian before building the ISO." >&2
  exit 2
fi

mkdir -p "$OUTPUT_DIR" "$BUILD_DIR"
install -m 0755 "$CLOUDOS_ROOT/scripts/cloudos-agent.sh" "$INCLUDES_DIR/usr/local/bin/cloudos-agent.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/cloudos-firstboot-ui.sh" "$INCLUDES_DIR/usr/local/bin/cloudos-firstboot-ui.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/cloudos-boot-menu.sh" "$INCLUDES_DIR/usr/local/bin/cloudos-boot-menu.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/import-qcow2-system.sh" "$INCLUDES_DIR/usr/local/bin/import-qcow2-system.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/download-image.sh" "$INCLUDES_DIR/usr/local/bin/download-image.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/tci-bootctl.sh" "$INCLUDES_DIR/usr/local/bin/tci-bootctl.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/materialize-disk-image.sh" "$INCLUDES_DIR/usr/local/bin/materialize-disk-image.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/launch-qcow2-qemu.sh" "$INCLUDES_DIR/usr/local/bin/launch-qcow2-qemu.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/materialize-windows10-uefi.sh" "$INCLUDES_DIR/usr/local/bin/materialize-windows10-uefi.sh"
install -m 0755 "$CLOUDOS_ROOT/scripts/enable-ssh-debug.sh" "$INCLUDES_DIR/usr/local/bin/enable-ssh-debug.sh"
install -m 0644 "$CLOUDOS_ROOT/systemd/cloudos-agent.service" "$INCLUDES_DIR/etc/systemd/system/cloudos-agent.service"
install -m 0644 "$CLOUDOS_ROOT/systemd/cloudos-boot-menu.service" "$INCLUDES_DIR/etc/systemd/system/cloudos-boot-menu.service"
install -m 0600 "$CLOUDOS_ROOT/agent/cloudos-agent.example.json" "$INCLUDES_DIR/etc/tci/cloudos-agent.json"
install -m 0644 "$CLOUDOS_ROOT/boot/manifest.example.json" "$INCLUDES_DIR/etc/tci/boot-manifest.example.json"
rsync -a --delete "$CONFIG_SRC/" "$BUILD_DIR/config/"

cd "$BUILD_DIR"
lb clean --purge || true
lb config \
  --mode debian \
  --distribution bookworm \
  --architectures amd64 \
  --binary-images iso-hybrid \
  --archive-areas "$LB_ARCHIVE_AREAS" \
  --mirror-bootstrap "$LB_MIRROR_BOOTSTRAP" \
  --mirror-chroot "$LB_MIRROR_CHROOT" \
  --mirror-chroot-security "$LB_MIRROR_SECURITY" \
  --mirror-binary "$LB_MIRROR_BINARY" \
  --mirror-binary-security "$LB_MIRROR_SECURITY" \
  --bootappend-live "boot=live components hostname=cloudos username=tci"
lb build

iso_path="$(find "$BUILD_DIR" -maxdepth 1 -type f -name '*.iso' | head -n 1)"
if [[ -z "$iso_path" ]]; then
  echo "live-build completed but no ISO was found in $BUILD_DIR" >&2
  exit 3
fi

cp -f "$iso_path" "$OUTPUT_DIR/cloudos-live-amd64.iso"
echo "$OUTPUT_DIR/cloudos-live-amd64.iso"

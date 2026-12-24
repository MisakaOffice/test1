#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLOUDOS_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
# Build artifacts stay under cloudos/output via CLOUDOS_ROOT/output.
OUTPUT_DIR="$CLOUDOS_ROOT/output"
BUILD_DIR="$CLOUDOS_ROOT/build/live-build"
CONFIG_SRC="$SCRIPT_DIR/config"
INCLUDES_DIR="$BUILD_DIR/config/includes.chroot"
CLIENT_DIR="$CLOUDOS_ROOT/../cloudos-client"
ELECTRON_DIST_DIR="$CLIENT_DIR/node_modules/electron/dist"
CORE_DIR="$CLOUDOS_ROOT/core"
if [[ -n "${CLOUDOS_WINDOWS_HELPERS:-}" ]]; then
  CLOUDOS_WINDOWS_HELPERS="$(realpath -e -- "$CLOUDOS_WINDOWS_HELPERS")"
  export CLOUDOS_WINDOWS_HELPERS
fi
LB_MIRROR_BOOTSTRAP="${LB_MIRROR_BOOTSTRAP:-http://mirrors.tuna.tsinghua.edu.cn/debian/}"
LB_MIRROR_CHROOT="${LB_MIRROR_CHROOT:-$LB_MIRROR_BOOTSTRAP}"
LB_MIRROR_BINARY="${LB_MIRROR_BINARY:-$LB_MIRROR_BOOTSTRAP}"
LB_MIRROR_SECURITY="${LB_MIRROR_SECURITY:-http://mirrors.tuna.tsinghua.edu.cn/debian-security/}"
LB_ARCHIVE_AREAS="${LB_ARCHIVE_AREAS:-main contrib non-free-firmware non-free}"

if ! command -v lb >/dev/null 2>&1; then
  echo "live-build command 'lb' not found. Install live-build on Debian before building the ISO." >&2
  exit 2
fi

for input in package.json out/main/index.js out/preload/index.js out/renderer/index.html; do
  if [[ ! -f "$CLIENT_DIR/$input" ]]; then
    echo "Missing cloudos-client/$input. Run npm run build in cloudos-client before building the ISO." >&2
    exit 2
  fi
done

if [[ ! -x "$ELECTRON_DIST_DIR/electron" ]]; then
  echo "Linux Electron runtime is missing. Run npm install on Debian before building the ISO." >&2
  exit 2
fi

export GOWORK=off GOARCH=amd64 CGO_ENABLED=0
if [[ ! -f "$CORE_DIR/go.mod" ]] || [[ "$(go -C "$CORE_DIR" list -m)" != clouddesktop/cloudos/core ]]; then
  echo "The cloudos/core module and its Go toolchain are required." >&2
  exit 2
fi
mkdir -p "$OUTPUT_DIR" "$BUILD_DIR"
cd "$BUILD_DIR"
if [[ -d config ]]; then
  lb clean --purge
fi
rsync -a --delete-excluded --exclude='/includes.chroot/' "$CONFIG_SRC/" "$BUILD_DIR/config/"
install -D -m 0440 "$CONFIG_SRC/includes.chroot/etc/sudoers.d/tci-cloudos-runtime" "$INCLUDES_DIR/etc/sudoers.d/tci-cloudos-runtime"
install -D -m 0644 "$CONFIG_SRC/includes.chroot/etc/live/tools/cloudos-reboot.conf" "$INCLUDES_DIR/etc/live/tools/cloudos-reboot.conf"
install -d -m 0755 "$INCLUDES_DIR/etc/tci"
install -d -m 0755 "$INCLUDES_DIR/usr/local/libexec"
install -d -m 0755 "$INCLUDES_DIR/usr/lib/cloudos-electron"
rsync -a --delete "$ELECTRON_DIST_DIR/" "$INCLUDES_DIR/usr/lib/cloudos-electron/"
install -d -m 0755 "$INCLUDES_DIR/usr/bin"
ln -sfn /usr/lib/cloudos-electron/electron "$INCLUDES_DIR/usr/bin/electron"
factory_hash="$(python3 -B "$SCRIPT_DIR/gui-native-media/package.py" stage-factory-efi --root "$INCLUDES_DIR")"
[[ "$factory_hash" =~ ^[0-9a-f]{64}$ ]] || { echo 'Invalid factory EFI digest' >&2; exit 2; }
defaultboot_hash="$(python3 -B "$SCRIPT_DIR/gui-native-media/package.py" stage-defaultboot-efi --root "$INCLUDES_DIR")"
[[ "$defaultboot_hash" =~ ^[0-9a-f]{64}$ ]] || { echo 'Invalid default-boot selector digest' >&2; exit 2; }
factory_link="-X clouddesktop/cloudos/core/internal/factorynative.factoryEFIHash=$factory_hash"
fleet_version="$(git -C "$CLOUDOS_ROOT/.." describe --always --dirty --tags 2>/dev/null || echo dev)"
factory_link+=" -X clouddesktop/cloudos/core/internal/cloudfleet.Version=$fleet_version"
if [[ -n "${CLOUDOS_INSTANCE_MANAGER:-}${CLOUDOS_INSTANCE_BCD:-}${CLOUDOS_INSTANCE_MANAGER_SHA256:-}" ]]; then
  manager_hash="$(python3 -B "$SCRIPT_DIR/gui-native-media/package.py" stage-instance-boot --root "$INCLUDES_DIR" --manager "${CLOUDOS_INSTANCE_MANAGER:?}" --cold "${CLOUDOS_INSTANCE_BCD:?}" --sha256 "${CLOUDOS_INSTANCE_MANAGER_SHA256:?}")"
  [[ "$manager_hash" =~ ^[0-9a-f]{64}$ ]] || exit 2
  factory_link+=" -X clouddesktop/cloudos/core/internal/factorynative.instanceManagerHash=$manager_hash"
fi
for tool in cloudos-runtime cloudos-fleet cloudos-factory-native cloudos-install cloudos-capture cloudos-expand cloudos-systems cloudos-linux-root cloudos-linux-shutdown; do
  GOOS=linux go -C "$CORE_DIR" build -trimpath -ldflags "$factory_link" -o "$INCLUDES_DIR/usr/local/libexec/$tool" "./cmd/$tool"
done
install -d -m 0755 "$INCLUDES_DIR/usr/local/sbin"
for admin_tool in cloudos-lan-provision; do
  GOOS=linux go -C "$CORE_DIR" build -trimpath -o "$INCLUDES_DIR/usr/local/sbin/$admin_tool" "./cmd/$admin_tool"
  chmod 0700 "$INCLUDES_DIR/usr/local/sbin/$admin_tool"
done
install -d -m 0755 "$INCLUDES_DIR/usr/local/share/cloudos/windows"
GOOS=windows go -C "$CORE_DIR" build -trimpath -o "$INCLUDES_DIR/usr/local/share/cloudos/windows/cloudos-vhdxprep.exe" ./cmd/cloudos-vhdxprep
go run "$SCRIPT_DIR/stage-datamount.go" "$CLOUDOS_ROOT/.." "$INCLUDES_DIR"
test -s "$INCLUDES_DIR/usr/local/share/cloudos/windows/cloudos-datamount.exe"
install -D -m 0644 "$CLOUDOS_ROOT/boot/native-vhdx.example.json" "$INCLUDES_DIR/usr/local/share/cloudos/native-vhdx.example.json"
resolve_doc() {
  local rel="$1" candidate
  for candidate in "${CLOUDOS_DOCS_DIR:-E:/CloudOS-docs}/$rel" "$CLOUDOS_ROOT/../$rel"; do
    if [ -f "$candidate" ]; then printf '%s\n' "$candidate"; return 0; fi
  done
  return 1
}
if doc=$(resolve_doc cloudos-single-ssd-pilot.md); then
  install -D -m 0644 "$doc" "$INCLUDES_DIR/usr/local/share/doc/cloudos/single-ssd-pilot.md"
fi
if doc=$(resolve_doc cloudos-lan-guide.zh-CN.md); then
  install -D -m 0644 "$doc" "$INCLUDES_DIR/usr/local/share/doc/cloudos/cloudos-lan-guide.zh-CN.md"
fi
if doc=$(resolve_doc cloudos/core/internal/disklayout/README.md); then
  install -D -m 0644 "$doc" "$INCLUDES_DIR/usr/local/share/doc/cloudos/installer.md"
fi
if doc=$(resolve_doc cloudos/core/cmd/cloudos-vhdxprep/README.md); then
  install -D -m 0644 "$doc" "$INCLUDES_DIR/usr/local/share/doc/cloudos/winpe.md"
fi
for service in cloudos-boot-menu cloudos-gui cloudos-gui-session cloudos-fleet; do
  install -D -m 0644 "$CLOUDOS_ROOT/systemd/$service.service" "$INCLUDES_DIR/etc/systemd/system/$service.service"
done
install -d -m 0755 "$INCLUDES_DIR/opt/tci/cloudos/admin-client/out"
install -m 0644 "$CLIENT_DIR/package.json" "$INCLUDES_DIR/opt/tci/cloudos/admin-client/package.json"
rsync -a --delete "$CLIENT_DIR/out/" "$INCLUDES_DIR/opt/tci/cloudos/admin-client/out/"
chmod 0755 "$BUILD_DIR"/config/hooks/live/*.hook.chroot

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
  --bootappend-live "boot=live components hostname=cloudos username=tci live-config.noroot live-config.nottyautologin"
lb build

iso_path="$(find "$BUILD_DIR" -maxdepth 1 -type f -name '*.iso' | head -n 1)"
if [[ -z "$iso_path" ]]; then
  echo "live-build completed but no ISO was found in $BUILD_DIR" >&2
  exit 3
fi

cp -f "$iso_path" "$OUTPUT_DIR/cloudos-live-amd64.iso"
echo "$OUTPUT_DIR/cloudos-live-amd64.iso"

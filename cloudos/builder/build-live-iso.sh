#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLOUDOS_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
# Build artifacts stay under cloudos/output via CLOUDOS_ROOT/output.
OUTPUT_DIR="$CLOUDOS_ROOT/output"
BUILD_DIR="$CLOUDOS_ROOT/build/live-build"
CONFIG_SRC="$SCRIPT_DIR/config"
INCLUDES_DIR="$BUILD_DIR/config/includes.chroot"
ADMIN_CLIENT_DIR="$CLOUDOS_ROOT/../admin-client"
ADMIN_CLIENT_OUT="$ADMIN_CLIENT_DIR/out"
ELECTRON_DIST_DIR="$ADMIN_CLIENT_DIR/node_modules/electron/dist"
GUESTOOL_DIR="$CLOUDOS_ROOT/../guestool"
LB_MIRROR_BOOTSTRAP="${LB_MIRROR_BOOTSTRAP:-http://mirrors.tuna.tsinghua.edu.cn/debian/}"
LB_MIRROR_CHROOT="${LB_MIRROR_CHROOT:-$LB_MIRROR_BOOTSTRAP}"
LB_MIRROR_BINARY="${LB_MIRROR_BINARY:-$LB_MIRROR_BOOTSTRAP}"
LB_MIRROR_SECURITY="${LB_MIRROR_SECURITY:-http://mirrors.tuna.tsinghua.edu.cn/debian-security/}"
LB_ARCHIVE_AREAS="${LB_ARCHIVE_AREAS:-main contrib non-free-firmware non-free}"

if ! command -v lb >/dev/null 2>&1; then
  echo "live-build command 'lb' not found. Install live-build on Debian before building the ISO." >&2
  exit 2
fi

if [[ ! -f "$ADMIN_CLIENT_DIR/package.json" || ! -f "$ADMIN_CLIENT_OUT/main/index.js" || ! -f "$ADMIN_CLIENT_OUT/preload/index.js" || ! -f "$ADMIN_CLIENT_OUT/renderer/index.html" ]]; then
  echo "admin-client build output is missing. Run npm run build in admin-client before building the ISO." >&2
  exit 2
fi

if [[ ! -x "$ELECTRON_DIST_DIR/electron" ]]; then
  echo "Linux Electron runtime is missing. Run npm install on Debian before building the ISO." >&2
  exit 2
fi

mkdir -p "$OUTPUT_DIR" "$BUILD_DIR"
if ! command -v go >/dev/null 2>&1; then
  echo "Go toolchain is required to build cloudos-agent and cloudos-runtime." >&2
  exit 2
fi
cd "$BUILD_DIR"
if [[ -d config ]]; then
  lb clean --purge
fi
rsync -a --delete-excluded --exclude='/includes.chroot/' "$CONFIG_SRC/" "$BUILD_DIR/config/"
install -D -m 0440 "$CONFIG_SRC/includes.chroot/etc/sudoers.d/tci-cloudos-runtime" "$INCLUDES_DIR/etc/sudoers.d/tci-cloudos-runtime"
install -D -m 0644 "$CONFIG_SRC/includes.chroot/etc/live/tools/cloudos-reboot.conf" "$INCLUDES_DIR/etc/live/tools/cloudos-reboot.conf"
install -d -m 0755 "$INCLUDES_DIR/usr/local/libexec"
install -d -m 0755 "$INCLUDES_DIR/usr/lib/cloudos-electron"
rsync -a --delete "$ELECTRON_DIST_DIR/" "$INCLUDES_DIR/usr/lib/cloudos-electron/"
install -d -m 0755 "$INCLUDES_DIR/usr/bin"
ln -sfn /usr/lib/cloudos-electron/electron "$INCLUDES_DIR/usr/bin/electron"
(cd "$GUESTOOL_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$INCLUDES_DIR/usr/local/libexec/cloudos-agent" ./cmd/guestool-linux)
(cd "$GUESTOOL_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$INCLUDES_DIR/usr/local/libexec/cloudos-runtime" ./cmd/cloudos-runtime)
(cd "$GUESTOOL_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$INCLUDES_DIR/usr/local/libexec/cloudos-factory-native" ./cmd/cloudos-factory-native)
(cd "$GUESTOOL_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$INCLUDES_DIR/usr/local/libexec/cloudos-install" ./cmd/cloudos-install)
for maintenance_tool in cloudos-capture cloudos-expand cloudos-systems; do
  (cd "$GUESTOOL_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$INCLUDES_DIR/usr/local/libexec/$maintenance_tool" "./cmd/$maintenance_tool")
done
install -d -m 0755 "$INCLUDES_DIR/usr/local/sbin"
for admin_tool in cloudos-lan-provision; do
  (cd "$GUESTOOL_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$INCLUDES_DIR/usr/local/sbin/$admin_tool" "./cmd/$admin_tool")
  chmod 0700 "$INCLUDES_DIR/usr/local/sbin/$admin_tool"
done
install -d -m 0755 "$INCLUDES_DIR/usr/local/share/cloudos/windows"
for native_tool in cloudos-vhdxprep cloudos-datamount; do
  (cd "$GUESTOOL_DIR" && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$INCLUDES_DIR/usr/local/share/cloudos/windows/$native_tool.exe" "./cmd/$native_tool")
done
install -D -m 0644 "$CLOUDOS_ROOT/boot/native-vhdx.example.json" "$INCLUDES_DIR/usr/local/share/cloudos/native-vhdx.example.json"
install -D -m 0644 "$CLOUDOS_ROOT/../docs/cloudos-single-ssd-pilot.md" "$INCLUDES_DIR/usr/local/share/doc/cloudos/single-ssd-pilot.md"
install -D -m 0644 "$CLOUDOS_ROOT/../docs/cloudos-lan-guide.zh-CN.md" "$INCLUDES_DIR/usr/local/share/doc/cloudos/cloudos-lan-guide.zh-CN.md"
install -D -m 0644 "$GUESTOOL_DIR/internal/disklayout/README.md" "$INCLUDES_DIR/usr/local/share/doc/cloudos/installer.md"
install -D -m 0644 "$GUESTOOL_DIR/cmd/cloudos-vhdxprep/README.md" "$INCLUDES_DIR/usr/local/share/doc/cloudos/winpe.md"
install -D -m 0644 "$GUESTOOL_DIR/cmd/cloudos-datamount/README.md" "$INCLUDES_DIR/usr/local/share/doc/cloudos/datamount.md"
for service in cloudos-agent cloudos-boot-menu cloudos-gui cloudos-gui-session; do
  install -D -m 0644 "$CLOUDOS_ROOT/systemd/$service.service" "$INCLUDES_DIR/etc/systemd/system/$service.service"
done
install -D -m 0600 "$CLOUDOS_ROOT/agent/cloudos-agent.example.json" "$INCLUDES_DIR/etc/tci/cloudos-agent.json"
install -d -m 0755 "$INCLUDES_DIR/opt/tci/cloudos/admin-client/out"
install -m 0644 "$ADMIN_CLIENT_DIR/package.json" "$INCLUDES_DIR/opt/tci/cloudos/admin-client/package.json"
rsync -a --delete "$ADMIN_CLIENT_OUT/" "$INCLUDES_DIR/opt/tci/cloudos/admin-client/out/"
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

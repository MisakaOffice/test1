#!/usr/bin/env bash
set -euo pipefail

IMAGE_PATH="${IMAGE_PATH:-}"
BOOT_MODE="${BOOT_MODE:-Legacy}"
OS_TYPE="${OS_TYPE:-}"
QEMU_PROFILE="${QEMU_PROFILE:-kvm-virtio}"
QEMU_MEMORY="${QEMU_MEMORY:-512M}"
QEMU_CPUS="${QEMU_CPUS:-2}"
QEMU_SNAPSHOT="${QEMU_SNAPSHOT:-1}"
QEMU_DISK_BUS="${QEMU_DISK_BUS:-}"
QEMU_NET="${QEMU_NET:-1}"
QEMU_NET_MODE="${QEMU_NET_MODE:-user}"
QEMU_BRIDGE_IF="${QEMU_BRIDGE_IF:-br0}"
QEMU_TAP_IF="${QEMU_TAP_IF:-tap0}"
QEMU_USB_DEVICES="${QEMU_USB_DEVICES:-}"
QEMU_DISPLAY_MODE="${QEMU_DISPLAY_MODE:-}"
QEMU_VNC_DISPLAY="${QEMU_VNC_DISPLAY:-:1}"
QEMU_SMBIOS_MODE="${QEMU_SMBIOS_MODE:-host}"
QEMU_EXIT_ACTION="${QEMU_EXIT_ACTION:-poweroff}"
QEMU_EXTRA_ARGS="${QEMU_EXTRA_ARGS:-}"
OVMF_CODE_PATH="${OVMF_CODE_PATH:-}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-}"
OVMF_VARS_PATH="${OVMF_VARS_PATH:-}"

if [[ -z "$IMAGE_PATH" ]]; then
  echo "IMAGE_PATH is required" >&2
  exit 2
fi

if [[ ! -f "$IMAGE_PATH" ]]; then
  echo "image file not found: $IMAGE_PATH" >&2
  exit 2
fi

require_command() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "required command not found: $1" >&2
    exit 2
  fi
}

require_command qemu-system-x86_64

if [[ "$QEMU_PROFILE" != "compat" && ! -e /dev/kvm ]]; then
  echo "KVM not available; falling back to QEMU_PROFILE=compat" >&2
  QEMU_PROFILE="compat"
fi

if [[ "$QEMU_NET_MODE" == "bridge" ]]; then
  require_command ip
  if ! ip link show "$QEMU_BRIDGE_IF" >/dev/null 2>&1; then
    echo "bridge interface not found: $QEMU_BRIDGE_IF" >&2
    exit 2
  fi
  if ! ip link show "$QEMU_TAP_IF" >/dev/null 2>&1; then
    echo "tap interface not found: $QEMU_TAP_IF" >&2
    exit 2
  fi
fi

if [[ "$QEMU_PROFILE" != "compat" && "$QEMU_PROFILE" != "kvm-virtio" && "$QEMU_PROFILE" != "passthrough" ]]; then
  echo "unsupported QEMU_PROFILE: $QEMU_PROFILE" >&2
  exit 2
fi

if [[ "$QEMU_NET_MODE" != "user" && "$QEMU_NET_MODE" != "bridge" && "$QEMU_NET_MODE" != "none" ]]; then
  echo "unsupported QEMU_NET_MODE: $QEMU_NET_MODE" >&2
  exit 2
fi

if [[ "$QEMU_SMBIOS_MODE" != "host" && "$QEMU_SMBIOS_MODE" != "none" ]]; then
  echo "unsupported QEMU_SMBIOS_MODE: $QEMU_SMBIOS_MODE" >&2
  exit 2
fi

if [[ "$QEMU_EXIT_ACTION" != "poweroff" && "$QEMU_EXIT_ACTION" != "reboot" && "$QEMU_EXIT_ACTION" != "none" ]]; then
  echo "unsupported QEMU_EXIT_ACTION: $QEMU_EXIT_ACTION" >&2
  exit 2
fi

if [[ -z "$QEMU_DISPLAY_MODE" ]]; then
  case "$OS_TYPE" in
    windows10|windows11)
      if [[ -n "${DISPLAY:-}" || -n "${WAYLAND_DISPLAY:-}" ]]; then
        QEMU_DISPLAY_MODE="gtk"
      else
        QEMU_DISPLAY_MODE="vnc"
      fi
      ;;
    *)
      QEMU_DISPLAY_MODE="serial"
      ;;
  esac
fi

if [[ "$QEMU_DISPLAY_MODE" != "serial" && "$QEMU_DISPLAY_MODE" != "vnc" && "$QEMU_DISPLAY_MODE" != "gtk" && "$QEMU_DISPLAY_MODE" != "none" ]]; then
  echo "unsupported QEMU_DISPLAY_MODE: $QEMU_DISPLAY_MODE" >&2
  exit 2
fi

if [[ "$QEMU_NET" == "0" ]]; then
  QEMU_NET_MODE="none"
fi

if [[ -z "$QEMU_DISK_BUS" ]]; then
  case "$OS_TYPE" in
    windows10|windows11)
      QEMU_DISK_BUS="sata"
      ;;
    *)
      QEMU_DISK_BUS="virtio"
      ;;
  esac
fi

if [[ "$QEMU_DISK_BUS" != "virtio" && "$QEMU_DISK_BUS" != "sata" && "$QEMU_DISK_BUS" != "ide" ]]; then
  echo "unsupported QEMU_DISK_BUS: $QEMU_DISK_BUS" >&2
  exit 2
fi

if [[ "$QEMU_PROFILE" == "compat" ]]; then
  machine_args=(-machine pc)
  cpu_args=()
else
  machine_args=(-machine q35,accel=kvm -enable-kvm)
  cpu_args=(-cpu host)
fi

args=(
  "${machine_args[@]}"
  "${cpu_args[@]}"
  -m "$QEMU_MEMORY"
  -smp "$QEMU_CPUS"
)

case "$QEMU_DISK_BUS" in
  virtio)
    args+=(
      -drive "file=$IMAGE_PATH,format=qcow2,if=none,id=systemdisk"
      -device virtio-blk-pci,drive=systemdisk
    )
    ;;
  sata)
    args+=(
      -device ich9-ahci,id=sata
      -drive "file=$IMAGE_PATH,format=qcow2,if=none,id=systemdisk"
      -device ide-hd,drive=systemdisk,bus=sata.0
    )
    ;;
  ide)
    args+=(
      -drive "file=$IMAGE_PATH,format=qcow2,if=ide"
    )
    ;;
esac

case "$QEMU_DISPLAY_MODE" in
  serial)
    args+=(-nographic -serial mon:stdio)
    ;;
  vnc)
    args+=(-display none -vnc "$QEMU_VNC_DISPLAY" -serial mon:stdio)
    ;;
  gtk)
    args+=(-display gtk -serial mon:stdio)
    ;;
  none)
    args+=(-display none -serial mon:stdio)
    ;;
esac

dmi_value() {
  local name="$1"
  local path="/sys/class/dmi/id/$name"
  local value
  if [[ ! -r "$path" ]]; then
    return 0
  fi
  value="$(tr -d '\000\r\n' < "$path" | sed 's/[[:space:]]\+/ /g; s/^ //; s/ $//')"
  case "$value" in
    ""|"None"|"Not Specified"|"Not Applicable"|"To Be Filled By O.E.M."|"To be filled by O.E.M.")
      return 0
      ;;
  esac
  printf '%s' "$value"
}

smbios_append_field() {
  local current="$1"
  local key="$2"
  local value="$3"
  if [[ -z "$value" ]]; then
    printf '%s' "$current"
    return
  fi
  value="${value//,/ }"
  value="${value//\\/ }"
  printf '%s,%s=%s' "$current" "$key" "$value"
}

if [[ "$QEMU_SMBIOS_MODE" == "host" ]]; then
  smbios_type1="type=1"
  smbios_type1="$(smbios_append_field "$smbios_type1" manufacturer "$(dmi_value sys_vendor)")"
  smbios_type1="$(smbios_append_field "$smbios_type1" product "$(dmi_value product_name)")"
  smbios_type1="$(smbios_append_field "$smbios_type1" version "$(dmi_value product_version)")"
  smbios_type1="$(smbios_append_field "$smbios_type1" serial "$(dmi_value product_serial)")"
  smbios_type1="$(smbios_append_field "$smbios_type1" uuid "$(dmi_value product_uuid)")"

  smbios_type2="type=2"
  smbios_type2="$(smbios_append_field "$smbios_type2" manufacturer "$(dmi_value board_vendor)")"
  smbios_type2="$(smbios_append_field "$smbios_type2" product "$(dmi_value board_name)")"
  smbios_type2="$(smbios_append_field "$smbios_type2" version "$(dmi_value board_version)")"
  smbios_type2="$(smbios_append_field "$smbios_type2" serial "$(dmi_value board_serial)")"

  if [[ "$smbios_type1" != "type=1" ]]; then
    args+=(-smbios "$smbios_type1")
  fi
  if [[ "$smbios_type2" != "type=2" ]]; then
    args+=(-smbios "$smbios_type2")
  fi
fi

if [[ "$BOOT_MODE" == "UEFI" ]]; then
  if [[ -z "$OVMF_CODE_PATH" ]]; then
    for candidate in \
      /usr/share/OVMF/OVMF_CODE_4M.fd \
      /usr/share/OVMF/OVMF_CODE.fd \
      /usr/share/OVMF/OVMF_CODE.secboot.fd; do
      if [[ -f "$candidate" ]]; then
        OVMF_CODE_PATH="$candidate"
        break
      fi
    done
  fi
  if [[ -z "$OVMF_CODE_PATH" || ! -f "$OVMF_CODE_PATH" ]]; then
    echo "BOOT_MODE=UEFI requires OVMF_CODE_PATH or installed OVMF firmware" >&2
    exit 2
  fi
  if [[ -z "$OVMF_VARS_TEMPLATE" ]]; then
    for candidate in \
      /usr/share/OVMF/OVMF_VARS_4M.fd \
      /usr/share/OVMF/OVMF_VARS.fd; do
      if [[ -f "$candidate" ]]; then
        OVMF_VARS_TEMPLATE="$candidate"
        break
      fi
    done
  fi
  if [[ -z "$OVMF_VARS_TEMPLATE" || ! -f "$OVMF_VARS_TEMPLATE" ]]; then
    echo "BOOT_MODE=UEFI requires OVMF_VARS_TEMPLATE or installed OVMF VARS firmware" >&2
    exit 2
  fi
  if [[ -z "$OVMF_VARS_PATH" ]]; then
    state_dir="$(dirname "$IMAGE_PATH")/.qemu-state"
    mkdir -p "$state_dir"
    OVMF_VARS_PATH="$state_dir/OVMF_VARS.fd"
  fi
  if [[ ! -f "$OVMF_VARS_PATH" ]]; then
    cp "$OVMF_VARS_TEMPLATE" "$OVMF_VARS_PATH"
  fi
  args+=(
    -drive "if=pflash,format=raw,readonly=on,file=$OVMF_CODE_PATH"
    -drive "if=pflash,format=raw,file=$OVMF_VARS_PATH"
  )
fi

if [[ "$QEMU_SNAPSHOT" == "1" ]]; then
  args+=(-snapshot)
fi

case "$QEMU_NET_MODE" in
  user)
    args+=(
      -netdev user,id=n0
      -device virtio-net-pci,netdev=n0
    )
    ;;
  bridge)
    args+=(
      -netdev "tap,id=n0,ifname=$QEMU_TAP_IF,script=no,downscript=no"
      -device virtio-net-pci,netdev=n0
    )
    ;;
  none)
    args+=(-nic none)
    ;;
esac

if [[ -n "$QEMU_USB_DEVICES" ]]; then
  args+=(-device qemu-xhci,id=xhci)
  IFS=',' read -r -a usb_devices <<< "$QEMU_USB_DEVICES"
  for device in "${usb_devices[@]}"; do
    [[ -z "$device" ]] && continue
    vendor="${device%%:*}"
    product="${device#*:}"
    if [[ -z "$vendor" || -z "$product" || "$vendor" == "$product" ]]; then
      echo "invalid QEMU_USB_DEVICES entry: $device; expected vendorid:productid" >&2
      exit 2
    fi
    args+=(
      -device "usb-host,vendorid=0x$vendor,productid=0x$product"
    )
  done
fi

echo "launch qcow2 with QEMU"
echo "image: $IMAGE_PATH"
echo "profile: $QEMU_PROFILE"
echo "memory: $QEMU_MEMORY"
echo "cpus: $QEMU_CPUS"
echo "boot mode: $BOOT_MODE"
echo "os type: $OS_TYPE"
echo "disk bus: $QEMU_DISK_BUS"
echo "display mode: $QEMU_DISPLAY_MODE"
if [[ "$QEMU_DISPLAY_MODE" == "vnc" ]]; then
  echo "vnc display: $QEMU_VNC_DISPLAY"
  echo "connect with: vncviewer $(hostname -I 2>/dev/null | awk '{print $1}')$QEMU_VNC_DISPLAY"
fi
echo "smbios mode: $QEMU_SMBIOS_MODE"
if [[ -n "$OVMF_CODE_PATH" ]]; then
  echo "ovmf code: $OVMF_CODE_PATH"
fi
if [[ -n "$OVMF_VARS_PATH" ]]; then
  echo "ovmf vars: $OVMF_VARS_PATH"
fi
echo "snapshot: $QEMU_SNAPSHOT"
echo "network mode: $QEMU_NET_MODE"
if [[ "$QEMU_NET_MODE" == "bridge" ]]; then
  echo "bridge interface: $QEMU_BRIDGE_IF"
  echo "tap interface: $QEMU_TAP_IF"
fi
if [[ -n "$QEMU_USB_DEVICES" ]]; then
  echo "usb devices: $QEMU_USB_DEVICES"
fi
echo "exit action: $QEMU_EXIT_ACTION"

# shellcheck disable=SC2206
extra_args=( $QEMU_EXTRA_ARGS )

run_exit_action() {
  local action="$1"
  case "$action" in
    none)
      echo "qemu exit action: none"
      ;;
    poweroff)
      echo "qemu exit action: poweroff"
      sync
      systemctl poweroff
      ;;
    reboot)
      echo "qemu exit action: reboot"
      sync
      systemctl reboot
      ;;
  esac
}

set +e
qemu-system-x86_64 "${args[@]}" "${extra_args[@]}"
qemu_rc="$?"
set -e
echo "qemu exited with status: $qemu_rc"
if [[ "$qemu_rc" -eq 0 ]]; then
  run_exit_action "$QEMU_EXIT_ACTION"
else
  echo "host exit action skipped because qemu failed"
fi
exit "$qemu_rc"

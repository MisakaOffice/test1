#!/usr/bin/env bash
set -euo pipefail

IMAGE_PATH="${IMAGE_PATH:-}"
BOOT_MODE="${BOOT_MODE:-Legacy}"
QEMU_MEMORY="${QEMU_MEMORY:-512M}"
QEMU_CPUS="${QEMU_CPUS:-2}"
QEMU_SNAPSHOT="${QEMU_SNAPSHOT:-0}"
QEMU_NET="${QEMU_NET:-1}"
QEMU_EXTRA_ARGS="${QEMU_EXTRA_ARGS:-}"
OVMF_CODE_PATH="${OVMF_CODE_PATH:-}"

if [[ -z "$IMAGE_PATH" ]]; then
  echo "IMAGE_PATH is required" >&2
  exit 2
fi

if [[ ! -f "$IMAGE_PATH" ]]; then
  echo "image file not found: $IMAGE_PATH" >&2
  exit 2
fi

if ! command -v qemu-system-x86_64 >/dev/null 2>&1; then
  echo "required command not found: qemu-system-x86_64" >&2
  exit 2
fi

args=(
  -machine pc
  -m "$QEMU_MEMORY"
  -smp "$QEMU_CPUS"
  -nographic
  -drive "file=$IMAGE_PATH,format=qcow2,if=virtio"
  -serial mon:stdio
)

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
  args+=(
    -drive "if=pflash,format=raw,readonly=on,file=$OVMF_CODE_PATH"
  )
fi

if [[ "$QEMU_SNAPSHOT" == "1" ]]; then
  args+=(-snapshot)
fi

if [[ "$QEMU_NET" == "1" ]]; then
  args+=(
    -netdev user,id=n0
    -device virtio-net-pci,netdev=n0
  )
else
  args+=(-nic none)
fi

echo "launch qcow2 with QEMU"
echo "image: $IMAGE_PATH"
echo "memory: $QEMU_MEMORY"
echo "cpus: $QEMU_CPUS"
echo "boot mode: $BOOT_MODE"
if [[ -n "$OVMF_CODE_PATH" ]]; then
  echo "ovmf code: $OVMF_CODE_PATH"
fi
echo "snapshot: $QEMU_SNAPSHOT"
echo "network: $QEMU_NET"

# shellcheck disable=SC2206
extra_args=( $QEMU_EXTRA_ARGS )

exec qemu-system-x86_64 "${args[@]}" "${extra_args[@]}"

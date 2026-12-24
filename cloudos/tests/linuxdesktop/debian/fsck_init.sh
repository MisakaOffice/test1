#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
mkdir -p /dev /sys /proc /tools
mount -t devtmpfs devtmpfs /dev
exec </dev/null >/dev/ttyS0 2>&1
trap 'echo QA_CHECK_STOPPED; busybox poweroff -f' EXIT
mount -t sysfs sysfs /sys
mount -t proc proc /proc
for module in virtio_pci virtio_blk ext4 loop; do modprobe "$module"; done
for attempt in $(busybox seq 1 30); do [ -b /dev/vdb ] && break; sleep 1; done
test "$(cat /sys/block/vda/ro)" = 1
mount -t ext4 -o ro,noload,nodev,nosuid /dev/vda /tools
for dir in dev proc sys; do mount --bind /$dir /tools/$dir; done
mount -t tmpfs tmpfs /tools/run
cp /audit.sh /tools/run/audit.sh
busybox chroot /tools /bin/bash /run/audit.sh
trap - EXIT
busybox poweroff -f

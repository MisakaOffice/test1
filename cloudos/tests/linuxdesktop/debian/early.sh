#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
mkdir -p /dev /proc /sys
mount -t devtmpfs devtmpfs /dev
exec </dev/null >/dev/ttyS0 2>&1
mount -t proc proc /proc
mount -t sysfs sysfs /sys
trap 'echo BUILDER_FAILURE; poweroff -f' EXIT
release=$(uname -r)
test -s /lib/modules/"$release"/modules.dep
for module in virtio_pci virtio_blk ext4 ahci sd_mod loop overlay squashfs; do
    modprobe "$module"
    test -d "/sys/module/$module"
    echo "INITRD_MODULE=$release/$module"
done
losetup --version | grep util-linux
blkid --version | grep util-linux
mkdir -p /source /payload
for attempt in $(busybox seq 1 20); do [ -b /dev/vdb ] && break; sleep 1; done
mount -t squashfs -o ro /dev/vdb /source
mount -t tmpfs tmpfs /source/mnt
for dir in dev sys proc; do mount --bind /$dir /source/$dir; done
cp /payload/* /source/mnt/
busybox chroot /source /bin/bash /mnt/install.sh
sync
echo BUILD_COMPLETE
trap - EXIT
poweroff -f

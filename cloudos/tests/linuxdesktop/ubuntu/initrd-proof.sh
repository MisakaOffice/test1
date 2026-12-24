#!/bin/sh
case "${1:-}" in prereqs) exit 0;; esac
case " $(cat /proc/cmdline) " in *' desktop_initrd_proof=1 '*) ;; *) exit 0;; esac
exec >/dev/ttyS0 2>&1
set -ex
blkid --version | grep util-linux
losetup --version | grep util-linux
for module in loop overlay ext4 virtio_pci virtio_blk; do
    modprobe "$module"
    echo "INITRD_MODPROBE_OK=$module"
done
count=0
while [ ! -b /dev/vda ]; do sleep 1; count=$((count + 1)); [ "$count" -lt 30 ]; done
blkid -p -o export /dev/vda | grep '^TYPE=ext4$'
dd if=/dev/zero of=/run/cloudos-loop-test bs=1024 count=4
loopdev=$(losetup --find --show --read-only /run/cloudos-loop-test)
[ "$(cat /sys/block/${loopdev##*/}/ro)" = 1 ]
losetup -d "$loopdev"
rm /run/cloudos-loop-test
echo INITRD_TOOLS_OK
sync
poweroff -f

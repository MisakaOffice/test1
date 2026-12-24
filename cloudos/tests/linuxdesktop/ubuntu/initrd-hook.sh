#!/bin/sh
set -eu
case "${1:-}" in prereqs) exit 0;; esac
. /usr/share/initramfs-tools/hook-functions
for name in blkid losetup; do
    rm -f "$DESTDIR/bin/$name" "$DESTDIR/sbin/$name" "$DESTDIR/usr/bin/$name" "$DESTDIR/usr/sbin/$name"
    copy_exec "/usr/sbin/$name" /sbin
done
for module in loop overlay ext4 virtio_blk virtio_pci; do manual_add_modules "$module"; done

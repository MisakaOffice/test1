#!/bin/bash
set -euxo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LC_ALL=C
exec >/dev/ttyS0 2>&1
mount -t proc proc /proc
mount -t sysfs sys /sys
mount -t tmpfs tmpfs /run
test "$(blockdev --getsize64 /dev/vdb)" = 268435456
version=$(uname -r)
test -d "/usr/lib/modules/$version"
install -m755 initrd-hook.sh /etc/initramfs-tools/hooks/cloudos-tools
install -Dm755 initrd-proof.sh /etc/initramfs-tools/scripts/init-premount/cloudos-proof
update-initramfs -u -k "$version"
source=/boot/initrd.img-$version
count=$(stat -c %s "$source")
test "$count" -lt 268435456
dd if="$source" of=/dev/vdb bs=4M conv=fsync status=none
printf 'EXPORT initrd %s %s\n' "$count" "$(sha256sum "$source" | cut -d' ' -f1)"
cd /
rm -rf /opt/desktop-initrd
sync
echo s >/proc/sysrq-trigger
echo u >/proc/sysrq-trigger
for attempt in $(seq 1 30); do
    grep -Eq ' / [^ ]+ ro[, ]' /proc/mounts && break
    sleep 1
done
grep -Eq ' / [^ ]+ ro[, ]' /proc/mounts
echo INITRD_PREPARED
echo o >/proc/sysrq-trigger
exec sleep infinity

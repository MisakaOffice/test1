#!/bin/bash
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
die() { printf 'FSCK_ERROR %s\n' "$*"; exit 1; }
check_fs() {
    local device=$1 path=$2 status=0 header state features
    [[ $(blockdev --getro "$device") == 1 ]] || die "writable device: $path"
    [[ $(blkid -p -s TYPE -o value "$device") == ext4 ]] || die "not ext4: $path"
    header=$(dumpe2fs -h "$device" 2>/dev/null)
    state=$(sed -n 's/^Filesystem state: *//p' <<<"$header")
    features=$(sed -n 's/^Filesystem features: *//p' <<<"$header")
    echo "FSCK_BEGIN path=$path state=$state"
    e2fsck -fn "$device" > /run/fsck.log 2>&1 || status=$?
    cat /run/fsck.log
    [[ $status == 0 && $state == clean && " $features " != *' needs_recovery '* ]] || die "path=$path state=$state e2fsck_exit=$status"
    printf 'FSCK_CLEAN path=%s state=clean e2fsck_exit=0 summary=%s\n' "$path" "$(tail -n 1 /run/fsck.log)"
}
[[ $(blockdev --getro /dev/vdb) == 1 ]] || die 'target not read-only'
pool=/dev/vdb2
[[ $(blkid -s PARTUUID -o value "$pool") == '@PART@' && $(blkid -s UUID -o value "$pool") == '@FS@' ]] || die 'wrong pool identity'
check_fs "$pool" pool
mkdir /run/pool
mount -t ext4 -o ro,noload,nodev,noexec,nosuid "$pool" /run/pool
cd /run/pool
for instance in aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb; do
    [[ -f cloudos-linux/$instance/v0/root.ext4 ]] || die "missing required root: $instance/v0"
done
count=0
for image in cloudos-linux/*/v*/root.ext4; do
    [[ $image =~ ^cloudos-linux/[0-9a-f]{32}/v[0-9]+/root\.ext4$ && $(realpath -e -- "$image") == "/run/pool/$image" && -f $image ]] || die "invalid root path: $image"
    device=$(losetup --find --show --read-only -- "$image")
    check_fs "$device" "$image"
    losetup -d "$device"
    count=$((count + 1))
done
cd /
umount /run/pool
echo "FSCK_ROOT_COUNT=$count"
echo QA_FSCK_COMPLETE

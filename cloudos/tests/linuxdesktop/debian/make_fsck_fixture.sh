#!/bin/bash
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $(blockdev --getsize64 /dev/vdb) == 100663296 && $(blockdev --getro /dev/vdb) == 0 ]]
printf 'label: gpt\nsize=8M,type=uefi\ntype=linux,uuid=@PART@\n' | sfdisk /dev/vdb
mkfs.ext4 -q -U '@FS@' /dev/vdb2
mkdir /run/pool
mount /dev/vdb2 /run/pool
base=/run/pool/cloudos-linux
for entry in aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/v0 aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/v1 bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/v0; do
    [[ '@CASE@' != missing-root || $entry != b*/v0 ]] || continue
    mkdir -p "$base/$entry"
    root=$base/$entry/root.ext4
    truncate -s 8M "$root"
    mkfs.ext4 -q -F "$root"
    if [[ '@CASE@' == dirty-root && $entry == */v1 ]]; then debugfs -w -R 'set_super_value state 0' "$root"; fi
done
umount /run/pool
if [[ '@CASE@' == corrupt-pool ]]; then debugfs -w -R 'set_inode_field / mode 0' /dev/vdb2; fi
sync
echo FIXTURE_CREATED

#!/bin/bash
set -euxo pipefail
exec >/dev/ttyS0 2>&1
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
test "$(blockdev --getsize64 /dev/vdb)" = 4294967296
status=0
e2fsck -fy /dev/vdb || status=$?
[ "$status" -le 1 ]
mount /dev/vdb /mnt
cp /run/desktop-check/probe.sh /mnt/usr/local/sbin/cloudos-x11-probe
cat >/mnt/home/desktop/.bash_profile <<'EOF'
if [ "$(tty)" = /dev/tty1 ]; then exec startx -- :0 vt1 -keeptty -nolisten tcp >"$HOME/.xsession-errors" 2>&1; fi
EOF
systemctl --root=/mnt mask serial-getty@ttyS0.service
umount /mnt
e2fsck -fn /dev/vdb
tune2fs -l /dev/vdb | grep -E '^Filesystem state:|^Filesystem features:'
sync
echo OFFLINE_FSCK_OK
echo o >/proc/sysrq-trigger
exec sleep infinity

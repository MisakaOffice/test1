#!/bin/bash
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
test "$(blkid -s TYPE -o value /dev/vdb)" = squashfs
test "$(cat /sys/block/vda/serial)" = DEBIAN-QA-NEW
mkfs.ext4 -q -m 1 -L DEBIAN-DESKTOP -E lazy_itable_init=0,lazy_journal_init=0 /dev/vda
mkdir /mnt/root
mount /dev/vda /mnt/root
unsquashfs -no-progress -processors 4 -force -dest /mnt/root /dev/vdb
root=/mnt/root
chroot "$root" useradd -m -s /bin/bash -U desktop
chroot "$root" passwd -l desktop
chroot "$root" passwd -l root
printf 'debian-desktop\n' > "$root/etc/hostname"
printf '127.0.0.1 localhost\n127.0.1.1 debian-desktop\n::1 localhost ip6-localhost\n' > "$root/etc/hosts"
: > "$root/etc/fstab"
mkdir -p "$root/etc/lightdm/lightdm.conf.d" "$root/etc/xdg/openbox"
printf '[Seat:*]\nautologin-user=desktop\nautologin-user-timeout=0\nautologin-session=openbox\nuser-session=openbox\n' > "$root/etc/lightdm/lightdm.conf.d/99-cloudos.conf"
printf '\nxmessage -center -buttons OK:0 -title "Debian Desktop" "Debian GNU/Linux - Openbox test desktop" &\n' >> "$root/etc/xdg/openbox/autostart"
install -m755 /mnt/probe.sh "$root/usr/local/sbin/cloudos-desktop-proof"
cat > "$root/etc/systemd/system/cloudos-desktop-proof.service" <<'UNIT'
[Unit]
Description=Report actual Debian X11 desktop session to serial
After=display-manager.service
[Service]
Type=oneshot
ExecStart=/usr/local/sbin/cloudos-desktop-proof
StandardOutput=tty
StandardError=tty
TTYPath=/dev/ttyS0
TimeoutStartSec=5min
[Install]
WantedBy=graphical.target
UNIT
chroot "$root" systemctl enable cloudos-desktop-proof.service lightdm.service
chroot "$root" systemctl set-default graphical.target
for unit in live-config.service live-boot.service NetworkManager-wait-online.service; do chroot "$root" systemctl mask "$unit"; done
truncate -s 0 "$root/etc/machine-id"
sync
umount "$root"
e2fsck -fn /dev/vda

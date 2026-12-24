#!/bin/bash
set -euxo pipefail
exec >/dev/ttyS0 2>&1
export DEBIAN_FRONTEND=noninteractive
export PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LANG=C
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t tmpfs tmpfs /run
mkdir -p /dev/pts /run/lock
mount -t devpts devpts /dev/pts
modprobe virtio_net
ip link set eth0 up
ip addr add 10.0.2.15/24 dev eth0
ip route add default via 10.0.2.2
rm -f /etc/resolv.conf
echo 'nameserver 10.0.2.3' >/etc/resolv.conf
growpart /dev/vda 1
resize2fs /dev/vda1
mount /dev/vda16 /boot
printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d
chmod 755 /usr/sbin/policy-rc.d
test "$(blockdev --getsize64 /dev/vdb)" = 4294967296
test "$(blockdev --getsize64 /dev/vdc)" = 134217728
test "$(blockdev --getsize64 /dev/vdd)" = 268435456
printf 'Acquire::Languages "none";\nAcquire::Retries "2";\nAcquire::https::Timeout "20";\nAcquire::http::Timeout "20";\n' >/etc/apt/apt.conf.d/99desktop-build
cat >/etc/apt/sources.list.d/ubuntu.sources <<'EOF'
Types: deb
URIs: https://mirrors.ustc.edu.cn/ubuntu
Suites: noble noble-updates noble-security
Components: main universe
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF
apt-get -o APT::Update::Error-Mode=any update
modules=$(apt-cache depends linux-image-generic | awk '/Depends: linux-modules-extra-[0-9]/{print $2; exit}')
test -n "$modules"
apt-get -y --no-install-recommends install xserver-xorg-core xserver-xorg-input-libinput xinit xauth openbox xterm xfonts-base x11-xserver-utils x11-utils dbus-x11 "$modules" "linux-image-${modules#linux-modules-extra-}" initramfs-tools xserver-xorg-legacy
apt-get clean
version=$(ls /boot/vmlinuz-*-generic | sort -V | tail -1 | sed 's|/boot/vmlinuz-||')
update-initramfs -u -k "$version"
mkfs.ext4 -F -L ubuntu-desktop /dev/vdb
mkdir -p /mnt/target
mount /dev/vdb /mnt/target
target=/mnt/target
for entry in /bin /boot /etc /lib /lib64 /opt /root /sbin /srv /usr /var; do cp -ax "$entry" "$target/"; done
mkdir -p "$target"/{dev,home,mnt,proc,run,sys,media}
rm -f "$target/usr/sbin/policy-rc.d" "$target/etc/resolv.conf"
ln -s /run/systemd/resolve/stub-resolv.conf "$target/etc/resolv.conf"
install -dm1777 "$target/tmp"
printf 'LABEL=ubuntu-desktop / ext4 defaults 0 1\n' >"$target/etc/fstab"
rm -rf "$target/var/lib/cloud" "$target/var/lib/apt/lists/"* "$target/var/log/"* "$target/etc/ssh/ssh_host_"*
touch "$target/etc/cloud/cloud-init.disabled"
: >"$target/etc/machine-id"
rm -f "$target/var/lib/dbus/machine-id" "$target/var/lib/systemd/random-seed" "$target/etc/netplan/50-cloud-init.yaml"
ln -s /etc/machine-id "$target/var/lib/dbus/machine-id"
chroot "$target" useradd -m -s /bin/bash desktop
mkdir -p "$target/etc/systemd/system/getty@tty1.service.d"
cat >"$target/etc/systemd/system/getty@tty1.service.d/autologin.conf" <<'EOF'
[Service]
ExecStart=
ExecStart=-/sbin/agetty --autologin desktop --noclear %I $TERM
EOF
cat >"$target/home/desktop/.bash_profile" <<'EOF'
if [ "$(tty)" = /dev/tty1 ]; then exec startx -- :0 vt1 -keeptty -nolisten tcp; fi
EOF
cat >"$target/home/desktop/.xinitrc" <<'EOF'
#!/bin/sh
xsetroot -solid '#264653'
xterm -geometry 84x24+40+50 -title 'Ubuntu Desktop' &
exec dbus-run-session -- openbox
EOF
chmod 755 "$target/home/desktop/.xinitrc"
chroot "$target" chown -R desktop:desktop /home/desktop
systemctl --root="$target" enable getty@tty1.service
systemctl --root="$target" mask systemd-networkd-wait-online.service ssh.service ssh.socket
cp /opt/desktop-build/probe.sh "$target/usr/local/sbin/cloudos-x11-probe"
rm -rf "$target/opt/desktop-build"
chmod 755 "$target/usr/local/sbin/cloudos-x11-probe"
cat >"$target/etc/systemd/system/cloudos-x11-proof.service" <<'EOF'
[Unit]
Description=Verify a local X11 desktop for an explicitly requested acceptance boot
ConditionKernelCommandLine=|desktop_proof=1
ConditionPathExists=|/run/cloudos-instance
After=getty@tty1.service
[Service]
Type=oneshot
TimeoutStartSec=300
ExecStart=/usr/local/sbin/cloudos-x11-probe
StandardOutput=tty
StandardError=tty
TTYPath=/dev/ttyS0
[Install]
WantedBy=multi-user.target
EOF
systemctl --root="$target" enable cloudos-x11-proof.service
for pair in "kernel:/boot/vmlinuz-$version:/dev/vdc" "initrd:/boot/initrd.img-$version:/dev/vdd"; do
    IFS=: read -r name source device <<<"$pair"
    test "$(stat -c %s "$source")" -le "$(blockdev --getsize64 "$device")"
    dd if="$source" of="$device" bs=4M conv=fsync status=none
    printf 'EXPORT %s %s %s\n' "$name" "$(stat -c %s "$source")" "$(sha256sum "$source" | cut -d' ' -f1)"
done
umount "$target"
e2fsck -fn /dev/vdb
sync
echo BUILD_COMPLETE
umount /boot
mount -o remount,ro /
echo o >/proc/sysrq-trigger
exec sleep infinity

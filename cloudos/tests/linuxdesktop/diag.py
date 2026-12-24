"""Append make_diagnostics() after the normal GRUB initrd; add systemd.wants=cloudos-gui-diagnostics.service."""

import gzip


CONFIG = '''case " $(cat /proc/cmdline) " in
    *' systemd.wants=cloudos-gui-diagnostics.service '*)
        if ! grep -qxF /scripts/init-top/cloudos-gui-diag /scripts/init-top/ORDER; then
            printf '\\n%s\\n' /scripts/init-top/cloudos-gui-diag >>/scripts/init-top/ORDER
        fi;;
esac
'''

INSTALL = '''#!/bin/sh
set -eu
mkdir -p /run/systemd/system /run/cloudos-gui-diag
chmod 0700 /run/cloudos-gui-diag
cp /cloudos-gui-diag.sh /run/cloudos-gui-diag/collect.sh
cp /cloudos-gui-diag.service /run/systemd/system/cloudos-gui-diagnostics.service
'''

UNIT = '''[Unit]
Description=Volatile CloudOS graphical diagnostics
DefaultDependencies=no
After=local-fs.target
Before=shutdown.target
Conflicts=shutdown.target
[Service]
Type=oneshot
ExecStart=/bin/sh /run/cloudos-gui-diag/collect.sh
StandardInput=null
StandardOutput=null
StandardError=null
TimeoutStartSec=120
'''

COLLECT = r'''#!/bin/sh
export LC_ALL=C SYSTEMD_COLORS=0 SYSTEMD_PAGER=cat
umask 077
scratch=/run/cloudos-gui-diag
uptime_seconds() { read -r elapsed rest </proc/uptime; printf '%s\n' "${elapsed%%.*}"; }
start=$(uptime_seconds)
snapshot() {
    printf 'cmdline: '; cat /proc/cmdline
    printf 'boot_id: '; cat /proc/sys/kernel/random/boot_id
    printf '\n[processes]\n'
    ps -ww -eo user,pid,ppid,tty,stat,comm,args | grep -Ei 'X(org|wayland)|lightdm|openbox|xterm|xmessage|xinit|startx|agetty|desktop-proof|x11-proof|session' | head -60
    printf '\n[seat and display]\n'
    timeout 2 loginctl list-sessions --no-pager
    ls -ld /tmp/.X11-unix /tmp/.X11-unix/X* /dev/dri/* /dev/tty1
    uid=$(id -u desktop) || return
    for auth in /home/desktop/.Xauthority /run/user/"$uid"/*authority* /run/lightdm/*/:*; do
        [ -e "$auth" ] || continue
        stat -c 'XAUTHORITY=%n owner=%U:%G mode=%a bytes=%s' "$auth"
    done
    display=:0
    auth=/home/desktop/.Xauthority
    for comm in openbox xterm xmessage; do
        pid=$(pgrep -u "$uid" -xo "$comm") || continue
        for key in DISPLAY XAUTHORITY; do
            value=$(tr '\000' '\n' </proc/"$pid"/environ | sed -n "s/^$key=//p" | head -1)
            [ -n "$value" ] || continue
            printf 'pid=%s %s=%s\n' "$pid" "$key" "$value"
            case "$key" in DISPLAY) display=$value;; XAUTHORITY) auth=$value;; esac
        done
        break
    done
    case "$display" in :[0-9]*) ;; *) display=:0;; esac
    printf '\n[X11 as desktop] DISPLAY=%s XAUTHORITY=%s\n' "$display" "$auth"
    xclient() { timeout 2 setpriv --reuid="$uid" --regid="$(id -g desktop)" --init-groups env DISPLAY="$display" XAUTHORITY="$auth" "$@"; }
    xclient xprop -root _NET_SUPPORTING_WM_CHECK _NET_CLIENT_LIST
    xclient xwininfo -root -tree >"$scratch/windows" 2>&1
    grep -Ei 'xterm|xmessage|openbox|debian desktop|ubuntu desktop' "$scratch/windows" | head -24
    head -100 "$scratch/windows"
    printf '\n[unit states and journal]\n'
    set -- -u cloudos-desktop-proof.service -u cloudos-x11-proof.service -u lightdm.service -u getty@tty1.service -u serial-getty@ttyS0.service
    timeout 3 journalctl -b --no-pager -o short-monotonic -n 50 "$@"
    timeout 2 systemctl show -p Id -p ActiveState -p SubState -p Result -p MainPID cloudos-desktop-proof.service cloudos-x11-proof.service lightdm.service
    for file in /var/log/lightdm/lightdm.log /var/log/lightdm/x-0.log /var/log/Xorg.0.log /home/desktop/.local/share/xorg/Xorg.0.log /home/desktop/.xsession-errors; do
        [ -f "$file" ] || continue
        printf '\n[%s]\n' "$file"; tail -14 "$file"
    done
}
for delay in 30 70; do
    remain=$((start + delay - $(uptime_seconds)))
    if [ "$remain" -gt 0 ]; then sleep "$remain"; fi
    snapshot >"$scratch/details" 2>&1
    {
        printf '\nCLOUDOS_GUI_DIAG_BEGIN t=%s\n' "$delay"
        head -c 32768 "$scratch/details"
        printf '\nCLOUDOS_GUI_DIAG_END t=%s\n' "$delay"
    } >"$scratch/block"
    cat "$scratch/block" >/dev/ttyS0
done
'''


def make_diagnostics() -> bytes:
    """Return a deterministic, additive gzip/newc member, without touching disk."""
    archive = bytearray()
    files = [('conf/conf.d/cloudos-gui-diag', 0o100644, CONFIG), ('scripts/init-top/cloudos-gui-diag', 0o100755, INSTALL),
             ('cloudos-gui-diag.service', 0o100644, UNIT), ('cloudos-gui-diag.sh', 0o100644, COLLECT), ('TRAILER!!!', 0, '')]
    for inode, (path, mode, text) in enumerate(files, 1):
        name = path.encode() + b'\0'
        payload = text.encode()
        fields = (inode, mode, 0, 0, 1, 0, len(payload), 0, 0, 0, 0, len(name), 0)
        archive.extend(b'070701' + ''.join(f'{field:08x}' for field in fields).encode() + name)
        archive.extend(bytes(-len(archive) % 4))
        archive.extend(payload)
        archive.extend(bytes(-len(archive) % 4))
    return gzip.compress(bytes(archive), mtime=0)

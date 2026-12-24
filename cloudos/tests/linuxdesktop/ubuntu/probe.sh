#!/bin/bash
set -eu
export DISPLAY=:0 XAUTHORITY=/home/desktop/.Xauthority LC_ALL=C
xclient() { runuser -u desktop --preserve-environment -- "$@"; }
instance= mode=
read -r -a words < /proc/cmdline
for word in "${words[@]}"; do
    case "$word" in
        cloudos.instance=*) instance=${word#*=};;
        cloudos.mode=*) mode=${word#*=};;
    esac
done
[[ $instance =~ ^[0-9a-f]{32}$ && ( $mode = restore || $mode = persist ) ]]
. /etc/os-release
printf 'DISTRO=%s\nINSTANCE=%s\nMODE=%s\nBOOT_ID=%s\n' "$PRETTY_NAME" "$instance" "$mode" "$(cat /proc/sys/kernel/random/boot_id)"
for attempt in $(seq 1 155); do
    if [ "$attempt" = 20 ] || [ "$attempt" = 70 ]; then
        loginctl list-sessions
        journalctl -b -u getty@tty1 --no-pager -n 15
        ps -C Xorg,openbox,xinit,xterm,login,agetty -o user,pid,tty,comm || true
        tail -25 /home/desktop/.xsession-errors /var/log/Xorg.0.log /home/desktop/.local/share/xorg/Xorg.0.log 2>/dev/null || true
    fi
    window=$(xclient xprop -root _NET_SUPPORTING_WM_CHECK 2>/dev/null | sed -n 's/.*# \(0x[0-9a-f]*\)$/\1/p')
    if [ -n "$window" ] && xclient xprop -id "$window" _NET_WM_NAME | grep -F Openbox && xclient xwininfo -root -tree | grep -F '("xterm" "XTerm")'; then
        printf 'PROC_CMDLINE='; cat /proc/cmdline
        uname -smr
        findmnt -n -o SOURCE,FSTYPE,OPTIONS /
        ps -C Xorg,openbox,xterm -o user,pid,comm,args
        xclient xdpyinfo | grep 'dimensions:'
        if [ -f /run/cloudos-instance ]; then
            grep -Fxq "id=$instance" /run/cloudos-instance
            grep -Fxq "mode=$mode" /run/cloudos-instance
            marker=/var/lib/cloudos-desktop-marker
            prior=absent
            if [ -e "$marker" ]; then
                read -r prior < "$marker"
                [[ $prior =~ ^[0-9a-f]{32}$ ]]
            fi
            tmp=$(mktemp /var/lib/.cloudos-desktop-marker.XXXXXX)
            printf '%s\n' "$instance" >"$tmp"
            mv -T "$tmp" "$marker"
            sync -f /var/lib
            printf 'MARKER_PRIOR=%s\nMARKER_WRITE=%s\n' "$prior" "$instance"
        fi
        printf 'GRAPHICAL_SESSION_OK\n'
        sleep 4
        systemctl --no-block poweroff
        exit 0
    fi
    sleep 1
done
exit 1

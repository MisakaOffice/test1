#!/bin/bash
set -eu
export DISPLAY=:0 XAUTHORITY=/home/desktop/.Xauthority LC_ALL=C
xclient() { runuser -u desktop --preserve-environment -- "$@"; }
instance= mode= proof=0
read -r -a words < /proc/cmdline
for word in "${words[@]}"; do
    case "$word" in
        cloudos.instance=*) instance=${word#*=};;
        cloudos.mode=*) mode=${word#*=};;
        cloudos.desktop-proof=1) proof=1;;
    esac
done
. /etc/os-release
printf 'DISTRO=%s\nINSTANCE=%s\nMODE=%s\nBOOT_ID=%s\nPROC_CMDLINE=' "$PRETTY_NAME" "$instance" "$mode" "$(cat /proc/sys/kernel/random/boot_id)"
cat /proc/cmdline
for attempt in $(seq 1 150); do
    window=$(xclient xprop -root _NET_SUPPORTING_WM_CHECK 2>/dev/null | sed -n 's/.*# \(0x[0-9a-fA-F]*\)$/\1/p')
    if [ -n "$window" ] && xclient xprop -id "$window" _NET_WM_NAME | grep -F Openbox &&
        pgrep -x Xorg >/dev/null && pgrep -u desktop -x openbox >/dev/null &&
        xclient xwininfo -root -tree | grep -F '"Debian Desktop"'; then
        xclient id
        uname -smr
        findmnt -n -o SOURCE,FSTYPE,OPTIONS /
        ps -C Xorg,openbox,xmessage -o user,uid,pid,comm
        xclient xdpyinfo | grep -E 'vendor string:|dimensions:'
        if [ -e /run/cloudos-instance ] || [ "$proof" = 1 ]; then
            [[ $instance =~ ^[0-9a-fA-F]{32}$ ]] || { echo INVALID_INSTANCE_ID; exit 1; }
            state=/var/lib/cloudos-desktop-qa
            install -d -m 0700 "$state"
            marker=$state/$instance
            previous=none
            if [ -f "$marker" ]; then read -r previous < "$marker"; fi
            current=$(cat /proc/sys/kernel/random/boot_id)
            printf '%s\n' "$current" > "$marker.new"
            mv "$marker.new" "$marker"
            sync -f "$state"
            printf 'PREVIOUS_MARKER=%s\nCURRENT_MARKER=%s\n' "$previous" "$current"
        fi
        printf 'GRAPHICAL_SESSION_OK\n'
        if [ -e /run/cloudos-instance ] || [ "$proof" = 1 ]; then sleep 5; systemctl --no-block poweroff; fi
        exit 0
    fi
    sleep 1
done
echo GRAPHICAL_SESSION_FAILED
journalctl -b -u lightdm --no-pager -n 20
exit 1

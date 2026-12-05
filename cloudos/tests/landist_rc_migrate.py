"""Run installed-P3 acceptance steps on the verified, isolated VMware child."""

import argparse
import gzip
import hashlib
import json
import os
import re
import secrets
import shutil
import subprocess
import time
from pathlib import Path

from landist_rc_vmware import (
    FINAL_PACKAGE, ISOLINUX, ISO, LIVE, MAX_CHILD, MIN_FREE, PARENT, PHOTOS, QEMU, ROOT, SOURCE, VERSION,
    guarded_parent, newc, require, stop_copy, windows_vmx,
)
from landist_windows_smoke import disk_sha256, inventory, vmrun


RC2 = "562d7ddb948a21336570c7eb90cb97a6ade81e3c3b1390b84903d7b7f689cd82"
HELPER = "a8aa2f6ddb47b7361bd5885537a923dd8273ff11e98f8ef8a3fb787402726661"
RUNTIME = "a6f53d0c3745e804c127a9ca545d18189748a41dab971755ec7103d0d04001a0"
CHILD = ROOT / "rc1-candidate-01-p3-3"
TARGET_UUID = "49252604-1820-4551-a202-000000000003"
UNIT = "landist-rc2-migrate.service"
FINAL_HELPER = "d1f88b3317def4b2009fef8f67ff151e5d570e59c15927c0b993508edc6cf33a"
FINAL_RUNTIME = "082be7b1c6510391349c8a170b83e3bf15dd7ce058ab9c45ef46c89f1cd6a2c2"
R1_RELEASE = "3b904c0a61907f225092bfee40e99d08fc709a25b27fa1cd1606260c5d50c624"
PROTECTED_VMXS = {os.path.normcase(Path(name)) for name in (
    r"D:\VMS\Cloudos\Cloudos.vmx", r"D:\VMS\debian\debian.vmx",
    r"E:\CloudOS-Logo-QA-20261204\candidate\CloudOS-Logo-Measurement.vmx",
)}


def stage_script(nonce, unit=UNIT, helper=HELPER, runtime=RUNTIME):
    remove_rc2_link = ""
    if unit != UNIT:
        wants = f"etc/systemd/system/multi-user.target.wants/{UNIT}"
        remove_rc2_link = f'''if test -L {wants}; then
    test "$(readlink {wants})" = '../{UNIT}'
    rm {wants}
fi
'''
    return f'''#!/bin/busybox sh
set -eu
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
finish() {{ status=$?; echo LANDIST_MIGRATION_SETUP:{nonce}:$status; sync; /usr/bin/busybox poweroff -f; }}
trap finish EXIT
mkdir -p /dev /proc /sys /target
mount -t devtmpfs devtmpfs /dev
mount -t proc proc /proc
mount -t sysfs sysfs /sys
for module in ahci sd_mod ext4; do modprobe "$module"; done
for attempt in 1 2 3 4 5; do test -b /dev/sda3 && break; sleep 1; done
test -b /dev/sda3
test ! -b /dev/sdb
test "$(blkid -s PARTUUID -o value /dev/sda3)" = 413e42ad-1124-4fd1-b24a-0b71a4381808
test "$(blkid -s UUID -o value /dev/sda3)" = '{TARGET_UUID}'
test "$(tr A-Z a-z </sys/class/dmi/id/product_uuid)" = 60184d56-1224-4004-8b00-182020261204
mount -t ext4 -o ro,noload /dev/sda3 /target
cd /target
echo '{helper}  usr/local/libexec/cloudos-factory-native' | sha256sum -c -
echo '{runtime}  usr/local/libexec/cloudos-runtime' | sha256sum -c -
test -f etc/systemd/system/multi-user.target.wants/../cloudos-gui.service
test ! -e etc/systemd/system/{unit}
test ! -e etc/systemd/system/multi-user.target.wants/{unit}
test ! -e usr/local/libexec/{unit}.sh
cd /
umount /target
mount -t ext4 -o rw,nosuid,nodev /dev/sda3 /target
cd /target
{remove_rc2_link}cp /qa-task /target/usr/local/libexec/{unit}.sh
chmod 0700 /target/usr/local/libexec/{unit}.sh
cp /qa-unit /target/etc/systemd/system/{unit}
chmod 0644 /target/etc/systemd/system/{unit}
ln -s ../{unit} /target/etc/systemd/system/multi-user.target.wants/{unit}
cd /
sync
umount /target
'''.encode("ascii")


def migration_script(nonce):
    return f'''#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
finish() {{ status=$?; echo LANDIST_BASELINE_MIGRATE_EXIT:{nonce}:$status; }}
trap finish EXIT
echo LANDIST_BASELINE_MIGRATE_START:{nonce}
test "$(findmnt -n -o UUID /)" = '{TARGET_UUID}'
test -d /sys/firmware/efi/efivars
test "$(tr A-Z a-z </sys/class/dmi/id/product_uuid)" = 60184d56-1224-4004-8b00-182020261204
echo '{HELPER}  /usr/local/libexec/cloudos-factory-native' | sha256sum -c -
echo '{RUNTIME}  /usr/local/libexec/cloudos-runtime' | sha256sum -c -
rm /etc/systemd/system/multi-user.target.wants/{UNIT}
helper=/usr/local/libexec/cloudos-factory-native
"$helper" baseline-status || echo LANDIST_PRE_MIGRATION_STATUS_UNAVAILABLE
"$helper" baseline-migrate
"$helper" baseline-status
printf '%s\\n' '{{}}' | /usr/local/libexec/cloudos-runtime desktop-lan status
'''.encode("ascii")


def reference_script(nonce, unit):
    monitor = '''worker_io() {
    for entry in /proc/[0-9]*; do
        [ "$(readlink "$entry/exe" 2>/dev/null || true)" = /usr/local/libexec/cloudos-runtime ] || continue
        command=$(tr '\\000' ' ' <"$entry/cmdline" 2>/dev/null) || continue
        case "$command" in *' internal-lan-worker ')
            awk '$1 == "rchar:" {print $2}' "$entry/io" 2>/dev/null && return 0
            ;;
        esac
    done
    return 1
}
root_diagnostics() {
    ps -eo pid,ppid,stat,wchan:24,args | grep -E 'internal-lan-worker|ntfs-3g|qemu-nbd' | head -n 15 || true
    findmnt -rn -o SOURCE,FSTYPE,OPTIONS | grep -E 'fuseblk|/dev/sda' | head -n 8 || true
    journalctl -b --no-pager -n 35 -p warning 2>&1 | cut -c 1-300 || true
}
'''
    polls = '''last_io=0
idle=0
for poll in $(seq 1 95); do
    status=$(lan_empty status) || { echo LANDIST_REFERENCE_CONTROL_ERROR; root_diagnostics; exit 1; }
    case "$status" in
        *'"phase":"done"'*) printf '%s\\n' "$status"; phase=done; break ;;
        *'"phase":"failed"'*|*'"phase":"cancelled"'*)
            printf '%s\\n' "$status"; echo LANDIST_REFERENCE_SERVICE_RESULT; root_diagnostics; exit 1 ;;
    esac
    if sample=$(worker_io) && [ -n "$sample" ] && [ "$sample" -gt "$last_io" ]; then
        delta=$((sample - last_io))
        if [ "$delta" -ge 1048576 ]; then
            last_io=$sample
            idle=0
        else
            idle=$((idle + 1))
        fi
        printf 'LANDIST_REFERENCE_IO poll=%s rchar=%s delta=%s idle=%s\\n' "$poll" "$sample" "$delta" "$idle"
    else
        idle=$((idle + 1))
        printf 'LANDIST_REFERENCE_IO poll=%s rchar=%s idle=%s\\n' "$poll" "${sample:-unavailable}" "$idle"
    fi
    if [ "$idle" -ge 6 ]; then
        echo LANDIST_REFERENCE_IDLE_TIMEOUT
        printf '%s\\n' "$status"
        root_diagnostics
        exit 1
    fi
    sleep 10
done
if [ "$phase" != done ]; then
    echo LANDIST_REFERENCE_ABSOLUTE_TIMEOUT
    printf '%s\\n' "$status"
    root_diagnostics
    exit 1
fi
'''
    return f'''#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
finish() {{ status=$?; sync; echo LANDIST_FINAL_REFERENCE_EXIT:{nonce}:$status; systemctl --no-block poweroff; }}
trap finish EXIT
echo LANDIST_FINAL_REFERENCE_START:{nonce}
test "$(findmnt -n -o UUID /)" = '{TARGET_UUID}'
test -d /sys/firmware/efi/efivars
test "$(tr A-Z a-z </sys/class/dmi/id/product_uuid)" = 60184d56-1224-4004-8b00-182020261204
echo '{FINAL_HELPER}  /usr/local/libexec/cloudos-factory-native' | sha256sum -c -
echo '{FINAL_RUNTIME}  /usr/local/libexec/cloudos-runtime' | sha256sum -c -
rm /etc/systemd/system/multi-user.target.wants/{unit}
helper=/usr/local/libexec/cloudos-factory-native
lan() {{ printf '%s\\n' "$2" | /usr/local/libexec/cloudos-runtime desktop-lan "$1"; }}
lan_empty() {{ lan "$1" '{{}}'; }}
{monitor}
before=$("$helper" baseline-status)
printf '%s\\n' "$before"
printf '%s\\n' "$before" | grep -q '"verification":"authenticated-catalog"'
printf '%s\\n' "$before" | grep -q '"version":"V1","draft":false'
if printf '%s\\n' "$before" | grep -q '"publishedRevision"'; then
    printf '%s\\n' "$before" | grep -Eq '"publishedRevision":1[,}}]'
    printf '%s\\n' "$before" | grep -Eq '"publishedReleaseId":"[0-9a-f]{{64}}"'
    echo LANDIST_FINAL_R1_READBACK:{nonce}
    exit 0
fi
lan_empty status
nic=
for link in /sys/class/net/*; do
    name=${{link##*/}}
    [ "$name" != lo ] || continue
    test -z "$nic"
    nic=$name
done
test -n "$nic"
ip link set "$nic" up
ip addr add 198.18.42.11/24 dev "$nic"
test -z "$(ip route show default)"
test -z "$(ip -6 route show default)"
echo LANDIST_FINAL_PVN:{nonce}:$nic:198.18.42.11:no-default-route
lan enter "{{\\"role\\":\\"sender\\",\\"interface\\":\\"$nic\\"}}"
/usr/local/sbin/cloudos-image-authorize win10-ltsc publish
lan_empty reference
phase=
{polls}
after=$("$helper" baseline-status)
printf '%s\\n' "$after"
printf '%s\\n' "$after" | grep -q '"verification":"authenticated-catalog"'
printf '%s\\n' "$after" | grep -q '"version":"V1","draft":false'
printf '%s\\n' "$after" | grep -Eq '"publishedRevision":1[,}}]'
printf '%s\\n' "$after" | grep -Eq '"publishedReleaseId":"[0-9a-f]{{64}}"'
lan_empty leave
'''.encode("ascii")


def update_script(nonce, unit, revision, release, resume=False, settle=False):
    draft = "true" if resume else "false"
    operation = "resume" if resume else "update"
    wait_devices = "sleep 12\nudevadm settle --timeout=15\n" if settle else ""
    return f'''#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
finish() {{ status=$?; echo LANDIST_FINAL_UPDATE_EXIT:{nonce}:$status; }}
trap finish EXIT
echo LANDIST_FINAL_UPDATE_START:{nonce}
test "$(findmnt -n -o UUID /)" = '{TARGET_UUID}'
test -d /sys/firmware/efi/efivars
test "$(tr A-Z a-z </sys/class/dmi/id/product_uuid)" = 60184d56-1224-4004-8b00-182020261204
test "$(ls /sys/class/net)" = lo
echo '{FINAL_HELPER}  /usr/local/libexec/cloudos-factory-native' | sha256sum -c -
echo '{FINAL_RUNTIME}  /usr/local/libexec/cloudos-runtime' | sha256sum -c -
rm /etc/systemd/system/multi-user.target.wants/{unit}
sync
before=$(/usr/local/libexec/cloudos-factory-native baseline-status)
printf '%s\\n' "$before"
printf '%s\\n' "$before" | grep -q '"version":"V1","draft":{draft}'
printf '%s\\n' "$before" | grep -Fq '"publishedRevision":{revision},"publishedReleaseId":"{release}"'
{wait_devices}/usr/local/sbin/cloudos-image-authorize win10-ltsc {operation}
/usr/local/libexec/cloudos-runtime desktop-image --system-id win10-ltsc --operation {operation}
'''.encode("ascii")


def retain_r1(folder, disk, firmware):
    snapshot = folder / "r1-retained"
    copy = snapshot / disk.name
    if snapshot.exists():
        require(snapshot.resolve() == snapshot and (snapshot / "receipt.json").is_file(), "Incomplete retained r1 snapshot")
        recorded = json.loads((snapshot / "receipt.json").read_bytes())
        require(recorded["releaseId"] == R1_RELEASE and recorded["packageSha256"] == FINAL_PACKAGE
                and copy.resolve() == copy and Path(recorded["snapshot"]) == copy
                and disk_sha256(copy, time.monotonic() + 25) == recorded["childSha256"], "Retained r1 differs")
        return recorded
    require(shutil.disk_usage(CHILD).free >= MIN_FREE + MAX_CHILD + disk.stat().st_size, "No space to retain r1 and bound the update")
    snapshot.mkdir()
    with disk.open("rb") as source_file, copy.open("xb") as output:
        shutil.copyfileobj(source_file, output, 4 << 20)
    digest = disk_sha256(copy, time.monotonic() + 25)
    require(digest == disk_sha256(disk, time.monotonic() + 25), "Retained r1 child digest differs")
    probe = subprocess.run([QEMU, "info", "--output=json", "--backing-chain", copy], timeout=20, check=True, capture_output=True)
    require([Path(item["filename"]) for item in json.loads(probe.stdout)] == [copy, PARENT], "Retained r1 backing chain differs")
    (snapshot / "boot.nvram").write_bytes(firmware)
    record = {"releaseId": R1_RELEASE, "packageSha256": FINAL_PACKAGE, "childSha256": digest,
              "snapshot": str(copy), "bytes": copy.stat().st_size}
    (snapshot / "receipt.json").write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    (PHOTOS / "landist-rc-r1-retained.json").write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    return record


def make_media(folder, nonce, final=False, update=False, resume=False, settle=False):
    files = folder / "media"
    (files / "isolinux").mkdir(parents=True)
    for name in ("isolinux.bin", "ldlinux.c32"):
        shutil.copyfile(ISOLINUX / name, files / "isolinux" / name)
    (files / "isolinux/isolinux.cfg").write_text("SERIAL 0 115200\nDEFAULT rc\nPROMPT 0\nTIMEOUT 1\nLABEL rc\n"
        " KERNEL /linux\n APPEND initrd=/initrd.img console=ttyS0,115200 rdinit=/migrate-stage quiet panic=5\n", encoding="ascii")
    kernel = (LIVE / f"vmlinuz-{VERSION}").read_bytes()
    initial = (LIVE / f"initrd.img-{VERSION}").read_bytes()
    require(hashlib.sha256(initial).hexdigest() == "5d001d840f6bd573da5b36a1c3417e2a6b58bc63ad8bd7d5dfe5e644a3005a59"
            and hashlib.sha256(kernel).hexdigest() == "85667e6c72245133bd7e3e80bac7d16b26fda15c0a3c68faa4b713850ea526cd",
            "Unexpected rescue media bytes")
    name = f"landist-final-{nonce}.service" if final else UNIT
    unit_timeout = 1000 if final else 180
    unit = ("[Unit]\nDescription=Disposable native acceptance step\nAfter=local-fs.target systemd-udev-settle.service\n"
            f"Before=cloudos-gui.service\n[Service]\nType=oneshot\nTimeoutStartSec={unit_timeout}\n"
            f"ExecStart=/usr/local/libexec/{name}.sh\nStandardOutput=tty\nStandardError=tty\nTTYPath=/dev/ttyS0\n"
            "[Install]\nWantedBy=multi-user.target\n").encode("ascii")
    stage = stage_script(nonce, name, FINAL_HELPER, FINAL_RUNTIME) if final else stage_script(nonce)
    task = update_script(nonce, name, 1, R1_RELEASE, resume, settle) if update else reference_script(nonce, name) if final else migration_script(nonce)
    overlay = newc([("migrate-stage", 0o100755, stage), ("qa-task", 0o100700, task), ("qa-unit", 0o100644, unit)])
    (files / "linux").write_bytes(kernel)
    (files / "initrd.img").write_bytes(initial + b"\0" * (-len(initial) % 4) + gzip.compress(overlay, mtime=0))
    output = folder / "stage.iso"
    subprocess.run([ISO, "-quiet", "-r", "-b", "isolinux/isolinux.bin", "-c", "isolinux/boot.cat", "-no-emul-boot",
                    "-boot-load-size", "4", "-boot-info-table", "-o", output, files], timeout=30, check=True, capture_output=True)
    return output


def await_marker(vmx, serial_name, prefix, timeout, graceful=False, child_cap=MAX_CHILD, free_floor=MIN_FREE, budget_check=None):
    folder = vmx.parent
    serial = folder / serial_name
    require(not serial.exists(), "Refusing stale serial file")
    until = time.monotonic() + timeout
    text = ""
    try:
        vmrun("start", vmx, "nogui")
        while time.monotonic() < until:
            if budget_check:
                budget_check()
            require((folder / "rc1-child.vmdk").stat().st_size <= child_cap and shutil.disk_usage(folder).free >= free_floor,
                    "Disposable migration exceeded scratch budget")
            try:
                with serial.open("rb") as input_file:
                    data = input_file.read((256 << 10) + 1)
                require(len(data) <= 256 << 10, "Migration serial evidence exceeds cap")
                text = data.decode("utf-8", "replace")
            except FileNotFoundError:
                pass
            if re.search(rf"^{re.escape(prefix)}\d+\r?$", text, re.M):
                if graceful:
                    deadline = time.monotonic() + 10
                    while time.monotonic() < deadline and os.path.normcase(vmx) in inventory():
                        if budget_check:
                            budget_check()
                        time.sleep(0.5)
                return text
            time.sleep(0.5)
        return text
    finally:
        stop_copy(vmx)


def attempt(final=False, update=False, resume=False):
    require(CHILD.resolve() == CHILD and not list(CHILD.glob("*.lck")), "Child not local and offline")
    install_nonce = "10eaba6fc67ed3e7ceae5cf6" if final else "e63c780bda5634d3985ab0a2"
    package = FINAL_PACKAGE if final else RC2
    installation = json.loads((PHOTOS / f"landist-rc-p3-targeted-{install_nonce}.json").read_bytes())
    require(installation["verifiedP3"] and installation["packageSha256"] == package and Path(installation["scratch"]) == CHILD,
            "No verified install of the selected package on this child")
    if update:
        reference = json.loads((PHOTOS / "landist-rc-final-reference-254153ced9fbeddcd12282d6.json").read_bytes())
        require(reference["referenceRegistered"] and reference["packageSha256"] == FINAL_PACKAGE
                and R1_RELEASE in reference["installedTail"], "No verified r1 registration for this package")
    if resume:
        update_evidence = json.loads((PHOTOS / "landist-rc-final-update-2e93ea6bc29057dd09bccc6f.json").read_bytes())
        require(update_evidence["packageSha256"] == FINAL_PACKAGE and '"draft":true' in update_evidence["installedTail"],
                "No confirmed final RC draft to resume")
    require(shutil.disk_usage(CHILD).free >= MIN_FREE + MAX_CHILD, "Insufficient disposable run headroom")
    nonce = secrets.token_hex(12)
    vmx = CHILD / "rc1.vmx"
    baseline = inventory()
    require(os.path.normcase(vmx) not in baseline, "Child is running")
    firmware = (SOURCE / "measure.nvram").read_bytes()
    bios = re.search(r'^uuid\.bios = "[^"\r\n]+"$', (SOURCE / "CloudOS-Logo-Measurement.vmx").read_text(encoding="utf8"), re.M)[0]
    settings = windows_vmx().replace('"ltsc.vmdk"', '"rc1-child.vmdk"').replace('"independent-nonpersistent"', '"independent-persistent"')
    settings = settings.replace('uuid.action = "create"', bios + '\nuuid.action = "keep"')
    with guarded_parent():
        probe = subprocess.run([QEMU, "info", "--output=json", "--backing-chain", CHILD / "rc1-child.vmdk"],
                               timeout=20, check=True, capture_output=True)
        chain = json.loads(probe.stdout)
        require([Path(item["filename"]) for item in chain] == [CHILD / "rc1-child.vmdk", PARENT], "Unexpected child backing chain")
        if update:
            snapshot = retain_r1(CHILD, CHILD / "rc1-child.vmdk", firmware)
            print(f"Retained r1: {snapshot['snapshot']}", flush=True)
        media = make_media(CHILD / f"acceptance-{nonce}", nonce, final, update, resume)
        setup_log = f"serial-migration-setup-{nonce}.log"
        run_log = f"serial-migration-installed-{nonce}.log"
        setup = settings.replace('firmware = "efi"', 'firmware = "bios"').replace('"serial.log"', f'"{setup_log}"')
        optical = media.relative_to(CHILD).as_posix()
        vmx.write_text(setup + f'ide0:0.present = "TRUE"\nide0:0.deviceType = "cdrom-image"\nide0:0.fileName = "{optical}"\n'
                       'ide0:0.startConnected = "TRUE"\nbios.bootOrder = "cdrom"\n', encoding="ascii")
        staged = await_marker(vmx, setup_log, f"LANDIST_MIGRATION_SETUP:{nonce}:", 55)
        migrated = ""
        segment = None
        finished = False
        if f"LANDIST_MIGRATION_SETUP:{nonce}:0" in staged:
            print("One-shot check staged; starting installed P3 via original EFI", flush=True)
            (CHILD / "boot.nvram").write_bytes(firmware)
            if final and not update:
                pvn = secrets.token_bytes(16)
                segment = pvn[:8].hex(" ") + "-" + pvn[8:].hex(" ")
                settings = settings.replace('ethernet0.present = "FALSE"', '\n'.join((
                    'ethernet0.present = "TRUE"', 'ethernet0.startConnected = "TRUE"',
                    'ethernet0.virtualDev = "e1000"', 'ethernet0.addressType = "generated"',
                    'ethernet0.connectionType = "pvn"', f'ethernet0.pvnID = "{segment}"',
                )))
            if update:
                settings = settings.replace('displayName = "CloudOS LAN QA Offline LTSC Copy"',
                                            f'displayName = "CloudOS LAN QA Draft {nonce}"')
            vmx.write_text(settings.replace('"serial.log"', f'"{run_log}"'), encoding="ascii")
            if update:
                print(f"Offline update attempt {nonce}; waiting for Windows marker and clean shutdown", flush=True)
                migrated, powered_off = await_windows(vmx, run_log, nonce)
                finished = powered_off and bool(windows_receipt(migrated, nonce))
            else:
                marker = "LANDIST_FINAL_REFERENCE_EXIT" if final else "LANDIST_BASELINE_MIGRATE_EXIT"
                duration = 1020 if final else 190
                migrated = await_marker(vmx, run_log, f"{marker}:{nonce}:", duration, graceful=final)
                finished = f"{marker}:{nonce}:0" in migrated
        next_inventory = inventory()
        result = {"packageSha256": package, "nonce": nonce, "before": sorted(baseline), "after": sorted(next_inventory),
                  "setupTail": staged[-2500:], "installedTail": migrated[-20000:],
                  "protectedVMsPreserved": (baseline & PROTECTED_VMXS) <= next_inventory}
        if update:
            firmware_events = []
            with (CHILD / "vmware.log").open("rb") as stream:
                for line in stream.read(2 << 20).decode("utf-8", "replace").splitlines():
                    if "Guest: About to do EFI boot:" in line:
                        firmware_events.append(line)
            result.update(windowsMarked=finished, poweredOffBeforeCleanup=powered_off if migrated else False,
                          retainedR1=snapshot, firmwareEvents=firmware_events)
        elif final:
            result.update(referenceRegistered=finished, privateSegment=segment if migrated else None)
        else:
            result["migrated"] = finished
        label = "rc-final-update" if update else "rc-final-reference" if final else "rc2-migrate"
        evidence = f"landist-{label}-{nonce}.json"
        (PHOTOS / evidence).write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
        require(result["protectedVMsPreserved"], "Protected running VMware inventory changed")
        require(finished, f"No successful acceptance receipt; see {evidence}")
        return result


def windows_receipt(text, nonce):
    draft = f"LANDIST_FINAL_UPDATE_EXIT:{nonce}:0"
    marker = rf"LANDIST_WINDOWS:{re.escape(nonce)}:r2:nativeVhd=True:marker=True:explorer=[1-9]\d*"
    lines = text.split("\n")[:-1]
    matches = [index for index, line in enumerate(lines) if re.fullmatch(marker, line.rstrip("\r"))]
    if len(matches) != 1 or not any(line.rstrip("\r") == draft for line in lines[:matches[0]]):
        return None
    return lines[matches[0]].rstrip("\r")


def await_windows(vmx, serial_name, nonce):
    serial = CHILD / serial_name
    require(not serial.exists(), "Refusing stale Windows serial evidence")
    text = ""
    until = time.monotonic() + 280
    try:
        vmrun("start", vmx, "gui")
        while time.monotonic() < until:
            require((CHILD / "rc1-child.vmdk").stat().st_size <= MAX_CHILD and shutil.disk_usage(CHILD).free >= MIN_FREE,
                    "Windows draft exceeded scratch budget")
            if serial.exists():
                with serial.open("rb") as stream:
                    data = stream.read((256 << 10) + 1)
                require(len(data) <= 256 << 10, "Windows serial exceeds 256 KiB")
                text = data.decode("utf-8", "replace")
            if re.search(rf"^LANDIST_FINAL_UPDATE_EXIT:{nonce}:[1-9][0-9]*\r?$", text, re.M):
                break
            if os.path.normcase(vmx) not in inventory():
                break
            time.sleep(2)
        return text, os.path.normcase(vmx) not in inventory()
    finally:
        stop_copy(vmx)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--migrate-verified-child", action="store_true")
    mode.add_argument("--register-final-reference", action="store_true")
    mode.add_argument("--boot-final-update-draft", action="store_true")
    mode.add_argument("--resume-final-update-draft", action="store_true")
    args = parser.parse_args()
    try:
        update = args.boot_final_update_draft or args.resume_final_update_draft
        print(json.dumps(attempt(args.register_final_reference or update, update,
                                 args.resume_final_update_draft), indent=2))
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")

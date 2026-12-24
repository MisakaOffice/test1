"""Run current coordinator binaries on a diskless VMware Linux guest, never a Windows acceptance test."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import time

from landist_private_lan import CORE, FIXTURE, ISO_TOOL, REPO, fixture_bytes, need, newc
from landist_vmware import SCRATCH, VMRUN, run_command, running_vms


def run(kernel_nbd=False, volume='E'):
    root = SCRATCH if volume == 'E' else Path('D:/CloudOS-Landist-QA')
    floor = (20 if volume == 'E' else 8) << 30
    allowance = (2 << 30) if volume == 'E' else (768 << 20)
    need(root.resolve() == root and shutil.disk_usage(root).free > floor + allowance, "insufficient scratch reserve")
    nonce = secrets.token_hex(12)
    work = root / ("linux-regression-" + nonce)
    work.mkdir()
    media = work / "media"
    (media / "isolinux").mkdir(parents=True)
    assets = fixture_bytes(FIXTURE)
    module = None
    if kernel_nbd:
        kit = REPO / '.tmp/single-vhdx-qa/owner-data-acceptance-20261203-233047-1a1471b0/alpine-kernel'
        kernel = (kit / 'boot/vmlinuz-virt').read_bytes()
        compressed = (kit / 'lib/modules/6.12.120-0-virt/kernel/drivers/block/nbd.ko.gz').read_bytes()
        need(hashlib.sha256(kernel).hexdigest() == 'da20a4cc8a98f0c6bc1c11afbd4b78a7e260f2548999eb1d2cbfc208f20a9344'
             and hashlib.sha256(compressed).hexdigest() == 'a27b329dc90a883a30341c1a1d5e99cf9353fd50a3ec837b6f0ee060a8689505', 'wrong kernel or module')
        assets['linux'] = kernel
        module = gzip.decompress(compressed)
    for name, data in assets.items():
        (media / name).write_bytes(data)
    init = f'''#!/bin/busybox sh
set -eu
bb() {{ /bin/busybox "$@"; }}
trap 'status=$?; echo CLOUDOS_LINUX_REGRESSION:{nonce}:$status; bb poweroff -f' EXIT
bb mount -t devtmpfs devtmpfs /dev
bb mount -t sysfs sysfs /sys
bb mount -t proc proc /proc
for dev in /sys/block/*; do test -e "$dev" || continue; case "$dev" in /sys/block/sr0|/sys/block/loop*|/sys/block/ram*) ;; *) echo "unexpected device: $dev"; exit 2 ;; esac; done
test "$(bb ls /sys/class/net)" = lo
bb ip link set lo up
bb mkdir -p /tmp
bb chmod 1777 /tmp
/qa/unpriv /bin/busybox id | bb grep -F 'uid=1000'
for suite in chunks lanservice coordinator; do /qa/unpriv /$suite -test.v -test.timeout 105s; done
/qa/unpriv /native -test.v -test.timeout 15s -test.run '^TestFinishPortableImport$'
'''.encode('ascii')
    suites = (("chunks", "./internal/distchunk"), ("lanservice", "./internal/lanservice"), ("coordinator", "./integration/landist"), ("native", "./internal/factorynative"))
    entries = []
    if module is not None:
        entries.append(('nbd.ko', 0o100444, module))
        suites = (("native", "./internal/factorynative"),)
        start = init.index(b'/qa/unpriv /bin/busybox id')
        init = init[:start] + b'''bb insmod /nbd.ko nbds_max=1 max_part=0
export CLOUDOS_TEST_KERNEL_NBD=1
/native -test.v -test.count=4 -test.timeout=100s -test.run '^(TestWithReadOnlyNBDKernel|TestNBDReleaseRequiresBothZeroSizeAndAbsentOwner)$'
'''
    entries.append(("regression-init", 0o100755, init))
    hashes = {}
    for name, package in suites:
        binary = work / name
        subprocess.run(["go", "test", "-c", "-trimpath", "-o", binary, package], cwd=CORE, check=True,
                       env={**os.environ, "GOWORK": "off", "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0", "GOPROXY": "off"}, timeout=90)
        data = binary.read_bytes()
        hashes[name] = hashlib.sha256(data).hexdigest()
        entries.append((name, 0o100755, data))
    with (media / "initrd.gz").open("ab") as stream:
        stream.write(b'\0' * (-stream.tell() % 4) + gzip.compress(newc(entries), compresslevel=1, mtime=0))
    (media / "isolinux/isolinux.cfg").write_text("SERIAL 0 115200\nDEFAULT qa\nPROMPT 0\nTIMEOUT 1\nLABEL qa\n "
        "KERNEL /linux\n APPEND initrd=/initrd.gz console=ttyS0,115200 rdinit=/regression-init quiet panic=-1\n", encoding="ascii")
    subprocess.run([ISO_TOOL, "-quiet", "-r", "-b", "isolinux/isolinux.bin", "-c", "isolinux/boot.cat", "-no-emul-boot",
                    "-boot-load-size", "4", "-boot-info-table", "-o", work / "test.iso", media], check=True, timeout=30)
    vmx = work / "test.vmx"
    vmx.write_text(f'''.encoding = "UTF-8"
config.version = "8"
virtualHW.version = "17"
guestOS = "otherlinux-64"
displayName = "CloudOS diskless regression {nonce}"
firmware = "bios"
memsize = "1536"
numvcpus = "2"
bios.bootOrder = "cdrom"
ide1:0.present = "TRUE"
ide1:0.deviceType = "cdrom-image"
ide1:0.fileName = "test.iso"
serial0.present = "TRUE"
serial0.fileType = "file"
serial0.fileName = "serial.log"
ethernet0.present = "FALSE"
floppy0.present = "FALSE"
usb.present = "FALSE"
sound.present = "FALSE"
sharedFolder.maxNum = "0"
mainMem.useNamedFile = "FALSE"
''', encoding="ascii")
    def active():
        return os.path.normcase(vmx) in running_vms(run_command([VMRUN, "-T", "ws", "list"]))
    try:
        run_command([VMRUN, "-T", "ws", "start", vmx, "nogui"], timeout=25)
        until = time.monotonic() + 145
        log = work / "serial.log"
        while time.monotonic() < until:
            need(shutil.disk_usage(work).free >= floor, "scratch safety floor reached")
            if log.exists():
                need(log.stat().st_size < 512 << 10, "serial exceeded limit")
                lines = log.read_text(errors="replace").splitlines()
                ends = [line for line in lines if line.startswith("CLOUDOS_LINUX_REGRESSION:" + nonce + ":")]
                if ends:
                    need(ends == ["CLOUDOS_LINUX_REGRESSION:" + nonce + ":0"] and lines.count("PASS") == len(hashes)
                         and not any("--- SKIP:" in line for line in lines), f"guest fixture failed or skipped tests: {log}")
                    report = {"scope": "Linux fixture, no native installation", "nonce": nonce, "binaries": hashes,
                              "serialSha256": hashlib.sha256(log.read_bytes()).hexdigest()}
                    (work / "result.json").write_text(json.dumps(report, indent=2), encoding="ascii")
                    return work
            time.sleep(1)
        raise TimeoutError(f"guest serial deadline: {work}")
    finally:
        if active():
            run_command([VMRUN, "-T", "ws", "stop", vmx, "hard"], timeout=20)
        need(not active(), "disposable regression guest still running")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run-diskless", required=True, action="store_true")
    parser.add_argument("--kernel-nbd", action="store_true", help="run read-only kernel NBD release tests instead of network fixtures")
    parser.add_argument("--volume", choices=('D','E'), default='E')
    args = parser.parse_args()
    print(run(args.kernel_nbd, args.volume))

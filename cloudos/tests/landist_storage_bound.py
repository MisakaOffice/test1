"""Measure real chunk writes to NTFS over capped scratch VMware VMDKs; never opens a NIC."""

import argparse
import ctypes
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

from landist_private_lan import CORE, ISO_TOOL, REPO, ROOT, VMRUN, need, newc, vmx_text
from landist_private_sender import BOOT
from landist_vmware import run_command, running_vms


WORK = {"E": ROOT / "storage-bound", "C": Path("C:/CloudOS-Landist-QA/storage-bound"),
        "D": REPO.parent / "CloudOS-Landist-QA/storage-bound"}
DISK_BYTES = 128 << 20
HOST_ALLOWANCE = 768 << 20
FLOOR = {"C": 20 << 30, "E": 20 << 30, "D": 8 << 30}
CASES = ("growable", "growable-compressed")
VDISK = VMRUN.with_name("vmware-vdiskmanager.exe")
MKNTFS = REPO / ".tmp/single-vhdx-qa/owner-data-acceptance-20261203-233047-1a1471b0/linux-root/debian/sbin/mkntfs"
MKNTFS_SHA = "97eaa17b1dfb9692854766b47549eef6714fc1cccd66f2511c7fb6d85fdcd372"
MAX_SERIAL = 128 << 10


def vmrun(*args):
    return run_command([VMRUN, "-T", "ws", *args], timeout=18)


def inventory():
    return running_vms(vmrun("list"))


def checked_asset(path, digest):
    need(path.resolve() == path and path.is_file() and path.stat().st_size <= 128 << 20, f"unsafe boot asset: {path}")
    data = path.read_bytes()
    need(hashlib.sha256(data).hexdigest() == digest, f"pinned boot asset differs: {path}")
    return data


def boot_script(nonce):
    need(re.fullmatch(r"[0-9a-f]{32}", nonce), "invalid fixture nonce")
    return f'''#!/bin/busybox sh
set -eux
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
bb() {{ /bin/busybox "$@"; }}
finish() {{ status=$?; echo CLOUDOS_STORAGE_EXIT:{nonce}:$status; bb poweroff -f; }}
trap finish EXIT
bb mkdir -p /dev /proc /sys /mnt/qa-disk
bb mount -t devtmpfs devtmpfs /dev
bb mount -t proc proc /proc
bb mount -t sysfs sysfs /sys
set -- /sys/class/net/*
test "$#:$1" = 1:/sys/class/net/lo
for kernel_module in mptspi sd_mod fuse; do modprobe "$kernel_module"; done
for attempt in 1 2 3 4 5; do test -b /dev/sda && break; bb sleep 1; done
test -b /dev/sda
set -- /sys/block/sd*
test "$#:$1" = 1:/sys/block/sda
test "$(bb cat /sys/block/sda/size)" = {DISK_BYTES // 512}
test -z "$(bb blkid /dev/sda || true)"
loader=/usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2
"$loader" --library-path /usr/lib/x86_64-linux-gnu /qa-mkntfs -F -Q -L CLOUDOS_QA /dev/sda
/usr/bin/ntfs-3g --version
/usr/bin/ntfs-3g -o rw,no_detach,norecover,noatime,nosuid,nodev,noexec,uid=0,gid=0,umask=0077,permissions,windows_names,posix_nlink /dev/sda /mnt/qa-disk &
driver=$!
for attempt in 1 2 3 4 5; do
    bb grep -q '^/dev/sda /mnt/qa-disk fuseblk ' /proc/mounts && break
    kill -0 "$driver"
    bb sleep 1
done
bb grep -q '^/dev/sda /mnt/qa-disk fuseblk ' /proc/mounts
bb sync
echo CLOUDOS_STORAGE_MOUNTED:{nonce}
bb sleep 5
zero="$(/storage-probe zero)"
bb sync
echo CLOUDOS_STORAGE_ZERO:{nonce}:$zero
bb sleep 5
result="$(/storage-probe mixed)"
bb sync
bb umount /mnt/qa-disk
wait "$driver"
echo CLOUDOS_STORAGE_READY:{nonce}:$result
'''.encode("ascii")


def build_boot(attempt, nonce):
    data = {name: checked_asset(source, digest) for source, (name, digest) in BOOT.items()}
    mkntfs = checked_asset(MKNTFS, MKNTFS_SHA)
    program = attempt / "storage-probe"
    env = {**os.environ, "GOWORK": "off", "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0", "GOPROXY": "off", "GOSUMDB": "off"}
    subprocess.run(["go", "build", "-trimpath", "-o", program, "./integration/landist/storageprobe"],
                   cwd=CORE, env=env, timeout=105, check=True)
    binary = program.read_bytes()
    need(binary.startswith(b"\x7fELF") and len(binary) < 16 << 20, "invalid storage probe binary")
    mask = gzip.compress(newc((("storage-probe", 0o100755, binary), ("pvn-init", 0o100755, boot_script(nonce)),
                               ("qa-mkntfs", 0o100755, mkntfs))), mtime=0)
    media = attempt / "media"
    (media / "isolinux").mkdir(parents=True)
    for name, content in data.items():
        (media / name).write_bytes(content + (b"\0" * (-len(content) % 4) + mask if name == "initrd" else b""))
    (media / "isolinux/isolinux.cfg").write_text("SERIAL 0 115200\nDEFAULT qa\nPROMPT 0\nTIMEOUT 1\nLABEL qa\n"
        " KERNEL /linux\n APPEND initrd=/initrd console=ttyS0,115200 rdinit=/pvn-init quiet panic=0\n", encoding="ascii")
    iso = attempt / "probe.iso"
    subprocess.run([ISO_TOOL, "-quiet", "-J", "-r", "-b", "isolinux/isolinux.bin", "-c", "isolinux/boot.cat",
                    "-no-emul-boot", "-boot-load-size", "4", "-boot-info-table", "-o", iso, media],
                   stdin=subprocess.DEVNULL, capture_output=True, timeout=30, check=True)
    return hashlib.sha256(binary).hexdigest()


def disk_vmx(iso):
    original = vmx_text("sender", "00 00 00 00 00 00 00 00-00 00 00 00 00 00 00 00")
    original = original.replace('memsize = "2048"', 'memsize = "1024"')
    original = original.replace('ide1:0.fileName = "probe.iso"', f'ide1:0.fileName = "{iso.as_posix()}"')
    original = original.replace('displayName = "CloudOS private LAN probe sender"', 'displayName = "CloudOS offline storage QA"')
    return "\n".join(line for line in original.splitlines() if not line.startswith("ethernet")) + '''
ethernet0.present = "FALSE"
scsi0.present = "TRUE"
scsi0.virtualDev = "lsilogic"
scsi0:0.present = "TRUE"
scsi0:0.fileName = "target.vmdk"
scsi0:0.mode = "independent-persistent"
log.rotateSize = "262144"
log.keepOld = "0"
'''


def allocated(path):
    from ctypes import wintypes

    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    read_size = kernel.GetCompressedFileSizeW
    read_size.argtypes = (wintypes.LPCWSTR, ctypes.POINTER(wintypes.DWORD))
    read_size.restype = wintypes.DWORD
    high = wintypes.DWORD()
    ctypes.set_last_error(0)
    low = read_size(str(path), ctypes.byref(high))
    if low == 0xFFFFFFFF and ctypes.get_last_error():
        raise ctypes.WinError(ctypes.get_last_error())
    return (high.value << 32) | low


def snapshot(disk):
    info = disk.stat()
    return {"fileBytes": info.st_size, "allocatedBytes": allocated(disk),
            "ntfsCompressed": bool(info.st_file_attributes & 0x800),
            "ntfsSparse": bool(info.st_file_attributes & 0x200)}


class Budget:
    def __init__(self, attempt, floor):
        self.attempt = attempt
        self.floor = floor
        self.peak = 0
        self.start_free = self.min_free = shutil.disk_usage(attempt).free

    def check(self):
        total = 0
        for entry in self.attempt.glob("**/*"):
            try:
                if entry.is_file():
                    total += allocated(entry)
            except FileNotFoundError:
                continue
        free = shutil.disk_usage(self.attempt).free
        self.peak = max(total, self.peak)
        self.min_free = min(free, self.min_free)
        need(total <= HOST_ALLOWANCE and free >= self.floor,
             "host budget exceeded; stop scratch guest")
        return total


def evidence(vmx, disk, budget, nonce):
    path = vmx.with_name("serial.log")
    done = f"CLOUDOS_STORAGE_EXIT:{nonce}:".encode()
    result = f"CLOUDOS_STORAGE_READY:{nonce}:".encode()
    zero = f"CLOUDOS_STORAGE_ZERO:{nonce}:".encode()
    mounted = f"CLOUDOS_STORAGE_MOUNTED:{nonce}".encode()
    mounted_disk = zero_disk = zero_guest = None
    deadline = time.monotonic() + 80
    while time.monotonic() < deadline:
        budget.check()
        if path.is_file():
            with path.open("rb") as stream:
                data = stream.read(MAX_SERIAL + 1)
            need(len(data) <= MAX_SERIAL, "serial evidence exceeded its limit")
            lines = data.split(b"\n")[:-1]
            zeros = [json.loads(line[len(zero):]) for line in lines if line.startswith(zero)]
            statuses = [int(line.strip().split(b":")[-1]) for line in lines if line.startswith(done)]
            if mounted_disk is None and not zeros and any(line.strip() == mounted for line in lines):
                mounted_disk = snapshot(disk)
            if zero_disk is None and len(zeros) == 1 and not statuses:
                zero_disk, zero_guest = snapshot(disk), zeros[0]
            if statuses:
                need(statuses == [0], f"guest failed; see {path}")
                results = [json.loads(line[len(result):]) for line in lines if line.startswith(result)]
                need(len(results) == 1 and mounted_disk is not None and zero_disk is not None,
                     f"missed a guest allocation checkpoint; see {path}")
                return {"zero": zero_guest, "mixed": results[0]}, {"mounted": mounted_disk, "zero": zero_disk}
        time.sleep(0.5)
    raise TimeoutError(f"scratch guest exceeded its runtime; see {path}")


def trial(attempt, case, nonce, budget):
    folder = attempt / case
    folder.mkdir()
    vmx, disk = folder / "probe.vmx", folder / "target.vmdk"
    need(vmx.resolve() == vmx and disk.resolve() == disk and folder.parent == attempt and case in CASES,
         "non-owned trial path")
    run_command([VDISK, "-c", "-s", "128MB", "-a", "lsilogic", "-t", "0", disk], timeout=22)
    if case.endswith("compressed"):
        run_command([os.environ.get("SystemRoot", "C:/Windows") + "/System32/compact.exe", "/c", "/i", "/f", disk], timeout=16)
    before = snapshot(disk)
    need(before["ntfsCompressed"] == case.endswith("compressed"), "unexpected host VMDK compression attribute")
    vmx.write_text(disk_vmx(attempt / "probe.iso"), encoding="ascii")
    started = time.monotonic()
    budget.check()
    checkpoints = {}
    try:
        vmrun("start", vmx, "nogui")
        result, checkpoints = evidence(vmx, disk, budget, nonce)
    except (OSError, RuntimeError, subprocess.SubprocessError) as error:
        result = {"error": str(error), "detail": str(getattr(error, "output", ""))[:1024]}
    finally:
        key = os.path.normcase(vmx)
        if key in inventory():
            try:
                vmrun("stop", vmx, "hard")
            except subprocess.CalledProcessError:
                if key in inventory():
                    raise
        need(key not in inventory(), "scratch VM is still running")
    after = snapshot(disk)
    need(after["ntfsCompressed"] == before["ntfsCompressed"] and after["fileBytes"] <= DISK_BYTES + (8 << 20),
         "host backing exceeded the fixed capacity or changed compression attribute")
    return {"elapsedSeconds": round(time.monotonic() - started, 2), "before": before, **checkpoints, "after": after,
            "hostAllocatedGrowthBytes": after["allocatedBytes"] - before["allocatedBytes"], "guest": result}


def smoke(volume):
    import msvcrt

    work = WORK[volume]
    floor = FLOOR[volume]
    need(os.name == "nt" and work.resolve() == work and shutil.disk_usage(work.anchor).free >= floor + HOST_ALLOWANCE,
         "untrusted scratch path or insufficient host headroom")
    work.mkdir(parents=True, exist_ok=True)
    lock_path = ROOT / "private-lan.lock"
    need(lock_path.resolve() == lock_path, "redirected scratch lock")
    with lock_path.open("ab") as lock:
        msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        baseline = inventory()
        roots = [Path(os.path.normcase(root)) for root in WORK.values()]
        need(not any(Path(path).is_relative_to(root) for path in baseline for root in roots), "another storage probe is running")
        need(shutil.disk_usage(work).free >= floor + HOST_ALLOWANCE, "host headroom fell before building the scratch fixture")
        nonce = secrets.token_hex(16)
        attempt = work / ("trial-" + nonce)
        attempt.mkdir()
        budget = Budget(attempt, floor)
        binary_hash = build_boot(attempt, nonce)
        result = {case: trial(attempt, case, nonce, budget) for case in CASES}
        after = inventory()
        need(baseline <= after, "unrelated running VM disappeared")
        final_allocated = budget.check()
        report = {"classification": "production-distchunk-staging-on-ntfs-no-network-no-native-boot", "scratch": str(attempt),
                  "diskCapacityBytes": DISK_BYTES, "hostVolume": volume, "scratchAllowanceBytes": HOST_ALLOWANCE, "diskFloorBytes": floor,
                  "probeBinarySHA256": binary_hash, "preservedRunningVMCount": len(baseline),
                  "startHostVolumeFreeBytes": budget.start_free, "minSampledHostVolumeFreeBytes": budget.min_free,
                  "peakSampledScratchAllocatedBytes": budget.peak, "finalScratchAllocatedBytes": final_allocated, "trials": result}
        (attempt / "result.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run-bounded-scratch", action="store_true", required=True)
    parser.add_argument("--volume", choices=WORK, default="E")
    args = parser.parse_args()
    try:
        report = smoke(args.volume)
        print(json.dumps(report, indent=2))
        if any("error" in result["guest"] for result in report["trials"].values()):
            parser.exit(1, "one or more scratch trials did not pass; see the report\n")
    except (ValueError, OSError, RuntimeError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()

"""Build or run a fresh, PVN-only sealed V0 sender with a host-write-denied extent."""

import argparse
import ctypes
import gzip
import hashlib
import json
import os
import re
import secrets
import shutil
import stat
import subprocess
import sys
import time
from contextlib import contextmanager
from pathlib import Path

from landist_private_lan import (CORE, FIXTURE, ISO_TOOL, RECEIVER, REPO, ROOT, SENDER, VMRUN,
                                 initrd_overlay, need, verify_backing, vmx_text)
from landist_vmware import SCRATCH, run_command, running_vms


SEGMENT = "e4 c7 1a eb 2d c8 f3 7b-c9 b2 e9 c4 97 19 3c 5c"
SOURCE = SCRATCH / "sealed-reference"
SIZE = 38658899968
DIGEST = "0b6f7fc59f8e22221ffcf13aec72affbefdd0904cec86eea1793e3810eb97890"
SYSTEM = "win10-ltsc"
MEMBER = "base.vhdx"
FLOOR = 20 << 30
BOOT_ALLOWANCE = 512 << 20
MIN_RECEIVER_FLOOR = 10 << 30
MIN_MONITOR_FLOOR = 8 << 30
HOST_HASH_SECONDS = 12 * 60
GUEST_VERIFY_MINUTES = 15
GUEST_INDEX_MINUTES = 20
GUEST_RUN_MINUTES = 60
PREVIEW_MINUTES = 22
LIVE = Path("E:/CloudOS-LTSC-Native-20261204-1600/menu-input/live")
BOOT = {
    LIVE / "vmlinuz-6.1.0-57-amd64": ("linux", "85667e6c72245133bd7e3e80bac7d16b26fda15c0a3c68faa4b713850ea526cd"),
    LIVE / "initrd.img-6.1.0-57-amd64": ("initrd", "5d001d840f6bd573da5b36a1c3417e2a6b58bc63ad8bd7d5dfe5e644a3005a59"),
    FIXTURE / "isolinux/isolinux.bin": ("isolinux/isolinux.bin", "4268efb5e3cd0686ff0a0d32269dc6d908229d9333d0f2792e3508a34383c76b"),
    FIXTURE / "isolinux/ldlinux.c32": ("isolinux/ldlinux.c32", "26cbd44c3a3dacbf3971cfbc04db539da07767fa00797f505044e2f68dcfae89"),
}


def approved_source():
    base, descriptor = SOURCE / MEMBER, SOURCE / "sealed-sender.json"
    for path in (base, descriptor):
        need(path.is_file() and path.resolve(strict=True) == path and
             not path.stat(follow_symlinks=False).st_file_attributes & stat.FILE_ATTRIBUTE_REPARSE_POINT,
             f"not a final local sealed reference: {path}")
    need(descriptor.stat().st_size < 4096, "unexpected host descriptor size")
    spec = json.loads(descriptor.read_text(encoding="utf-8"))
    expected = {"systemID": SYSTEM, "v0": {"path": str(base), "offset": 0, "size": SIZE, "sha256": DIGEST}}
    need(spec == expected and base.stat().st_size == SIZE and not base.stat().st_mode & stat.S_IWRITE,
         "source descriptor, file length or read-only attribute does not match the authorized seal")
    return base


def verify_reference_bytes(base):
    digest = hashlib.sha256()
    bytes_read = 0
    start = time.monotonic()
    latest = start
    progress("host-hash", bytesRead=0, totalBytes=SIZE, baselineSeconds=138.19, limitSeconds=HOST_HASH_SECONDS)
    with base.open("rb", buffering=0) as stream:
        while data := stream.read(16 << 20):
            digest.update(data)
            bytes_read += len(data)
            now = time.monotonic()
            need(bytes_read <= SIZE and now - start < HOST_HASH_SECONDS, "source hash exceeded byte or time bound")
            if now - latest >= 15:
                progress("host-hash", bytesRead=bytes_read, totalBytes=SIZE, elapsedSeconds=round(now - start, 2))
                latest = now
    need(bytes_read == SIZE and digest.hexdigest() == DIGEST, "final V0 extent digest mismatch")
    progress("host-hash-verified", bytesRead=bytes_read, sha256=DIGEST, elapsedSeconds=round(time.monotonic() - start, 2))


def progress(phase, **fields):
    print(json.dumps({"phase": phase, **fields}), flush=True)


class GuestReadBudget:
    def __init__(self):
        self.phase = None
        self.started = self.advanced = self.completed = 0
        self.warned = False

    def observe(self, line, now):
        if not line.startswith(b"{"):
            return
        try:
            record = json.loads(line)
        except (ValueError, UnicodeError):
            return
        if not isinstance(record, dict):
            return
        phase, count = record.get("phase"), record.get("bytesRead")
        if phase in ("guest-hash-verified", "pairing", "sending", "done", "failed", "cancelled"):
            self.phase = None
        elif phase in ("guest-hash", "guest-index") and type(count) is int and 0 <= count <= SIZE and record.get("totalBytes") == SIZE:
            if phase != self.phase:
                self.phase, self.started, self.completed = phase, now, -1
            if count > self.completed:
                self.completed, self.advanced, self.warned = count, now, False

    def check(self, now):
        if self.phase is None:
            return
        limit = GUEST_VERIFY_MINUTES if self.phase == "guest-hash" else GUEST_INDEX_MINUTES
        need(now - self.started < limit * 60, f"{self.phase} exceeded its {limit}-minute limit")
        idle = now - self.advanced
        need(idle < 5 * 60, f"{self.phase} did not advance for 5 minutes; inspect serial and host disk I/O")
        if idle >= 3 * 60 and not self.warned:
            progress("guest-read-slow", stage=self.phase, bytesRead=self.completed, totalBytes=SIZE,
                     secondsWithoutProgress=round(idle, 2))
            self.warned = True


def readonly_block_sender_available():
    source = CORE / "integration/landist/sealed-sender/main.go"
    return '"readonly-block-v0"' in source.read_text(encoding="utf-8")


def parse_volume_budgets(entries):
    budgets = {}
    for entry in entries:
        match = re.fullmatch(r"([A-Za-z]):[/\\],([0-9]{1,18}),([0-9]{1,18})", entry)
        need(match is not None, "use --receiver-volume-budget DRIVE:/,WORST_CASE_GROWTH_BYTES,MIN_FREE_BYTES")
        drive, growth, floor = match[1].upper(), int(match[2]), int(match[3])
        need(drive not in budgets and floor >= (MIN_RECEIVER_FLOOR if growth else MIN_MONITOR_FLOOR),
             "use distinct volumes, with a 10 GiB minimum growth-volume floor or 8 GiB monitor-only floor")
        budgets[drive] = (growth, floor)
    need(sum(growth for growth, _ in budgets.values()) >= SIZE,
         "combined receiver growth must cover at least the full logical V0; include installation overhead in the report")
    return budgets


def check_volume_budgets(budgets, receiver_drive, *, before_boot=False, during_run=False, usage=shutil.disk_usage):
    need(receiver_drive in budgets and budgets[receiver_drive][0] > 0,
         "the receiver VMX volume needs its own reported growth budget")
    sender_drive = SCRATCH.drive[0].upper()
    result = {}
    shortfalls = []
    for drive in sorted({sender_drive, *budgets}):
        growth, floor = budgets.get(drive, (0, FLOOR))
        free = usage(Path(f"{drive}:/")).free
        reserve = BOOT_ALLOWANCE if before_boot and drive == sender_drive else 0
        required = floor + (0 if during_run else growth) + reserve
        if free < required:
            shortfalls.append(f"{drive}: free {free} B below required {required} B")
        result[drive] = {"freeBytes": free, "declaredGrowthBytes": growth, "floorBytes": floor, "requiredBytes": required}
    need(not shortfalls, "; ".join(shortfalls) + "; keep V0 on HOLD")
    return result


def verify_receiver_pvn(text):
    ethernet = {}
    for line in text.splitlines():
        if not re.match(r"\s*ethernet[0-9]+\.", line, re.IGNORECASE):
            continue
        entry = re.fullmatch(r'\s*(ethernet[0-9]+\.[\w.:-]+)\s*=\s*"([^"\r\n]*)"\s*', line, re.IGNORECASE)
        need(entry is not None and entry[1].lower() not in ethernet, "invalid or duplicate receiver Ethernet setting")
        ethernet[entry[1].lower()] = entry[2]
    need(ethernet.get("ethernet0.present", "").upper() == "TRUE" and
         ethernet.get("ethernet0.startconnected", "TRUE").upper() == "TRUE" and
         ethernet.get("ethernet0.connectiontype", "").lower() == "pvn" and ethernet.get("ethernet0.pvnid") == SEGMENT and
         not any(key in ethernet for key in ("ethernet0.vnet", "ethernet0.networkname")) and
         all(key.startswith("ethernet0.") or not key.endswith(".present") or value.upper() == "FALSE"
             for key, value in ethernet.items()), "receiver VMX must have only the reserved connected PVN NIC, with no VMnet/bridge")


def verify_preview_console(vmx, text, pin):
    records = re.findall(r'^\s*serial0\.fileName\s*=\s*"([A-Za-z0-9._-]+\.log)"\s*$', text, re.MULTILINE)
    need(len(records) == 1, "missing dedicated receiver serial console")
    path = vmx.with_name(records[0])
    need(path.is_file() and path.resolve(strict=True) == path, "unsafe receiver serial console path")
    with path.open("rb") as stream:
        stream.seek(max(0, path.stat().st_size - (256 << 10)))
        recent = stream.read(256 << 10).splitlines()
    pins = [line for line in recent if line.startswith(b"QA_PVN_RECEIVER_PIN=")]
    need(pins and pins[-1] == f"QA_PVN_RECEIVER_PIN={pin}".encode("ascii"),
         "active console does not report the expected preview pin")
    progress("receiver-pvn-console", vmx=str(vmx), serial=str(path), pin=pin)


def receiver_ready(vmx, preview_pin=None):
    need(vmx is not None and vmx.is_absolute() and vmx.suffix.lower() == ".vmx" and vmx.resolve(strict=True) == vmx and
         vmx.is_relative_to(Path(vmx.anchor) / "CloudOS-Landist-QA") and not vmx.is_relative_to(ROOT) and
         vmx.is_file() and vmx.stat().st_size <= 128 << 10, "enter E's independent scratch receiver VMX, never a production VMX")
    text = vmx.read_text(encoding="utf-8-sig")
    verify_receiver_pvn(text)
    need(os.path.normcase(vmx) in inventory(), "approved scratch receiver VMX is not running")
    log = vmx.with_name("vmware.log")
    with log.open("rb") as stream:
        header = stream.read(64 << 10)
    configs = re.findall(rb"Config file: ([^\r\n]+)", header)
    if preview_pin is not None and len(configs) == 1 and configs[0].decode("ascii").lower() != str(vmx).lower():
        verify_preview_console(vmx, text, preview_pin)
    else:
        verify_backing(log, SEGMENT)
    return vmx.drive[0].upper()


def vmrun(*args):
    return run_command([VMRUN, "-T", "ws", *args], timeout=16)


def inventory():
    return running_vms(vmrun("list"))


@contextmanager
def deny_host_writes(path):
    from ctypes import wintypes

    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    create = kernel.CreateFileW
    create.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p, wintypes.DWORD,
                       wintypes.DWORD, wintypes.HANDLE)
    create.restype = wintypes.HANDLE
    close = kernel.CloseHandle
    close.argtypes = (wintypes.HANDLE,)
    invalid = ctypes.c_void_p(-1).value
    protected = create(str(path), 0x80000000, 1, None, 3, 0x80, None)
    if protected == invalid:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        for access in (0x40000000, 0x00010000):
            unexpected = create(str(path), access, 7, None, 3, 0x80, None)
            if unexpected != invalid:
                close(unexpected)
                raise RuntimeError("guard did not deny extent write/delete access")
            need(ctypes.get_last_error() in (5, 32), "could not verify denial of extent write/delete access")
        yield
    finally:
        close(protected)


def flat_vmdk(path):
    extent = path.as_posix()
    need(path == SOURCE / MEMBER and re.fullmatch(r"[A-Za-z]:/[A-Za-z0-9_./-]+/base\.vhdx", extent), "invalid extent path")
    extent = extent.replace("/", "\\")
    return f'''# Disk DescriptorFile
version=1
encoding="UTF-8"
CID=01234567
parentCID=ffffffff
createType="monolithicFlat"

RDONLY {SIZE // 512} FLAT "{extent}" 0

ddb.adapterType = "lsilogic"
ddb.geometry.cylinders = "1024"
ddb.geometry.heads = "255"
ddb.geometry.sectors = "63"
'''


def sender_vmx(network=True):
    text = vmx_text("sender", SEGMENT)
    if not network:
        text = "\n".join(line for line in text.splitlines() if not line.startswith("ethernet")) + '\nethernet0.present = "FALSE"\n'
    return text + '''scsi0.present = "TRUE"
scsi0.virtualDev = "lsilogic"
scsi0:0.present = "TRUE"
scsi0:0.fileName = "source.vmdk"
scsi0:0.mode = "independent-persistent"
'''


def sender_init(nonce, pin, preview=False, utc_epoch=None):
    need(re.fullmatch(r"[0-9a-f]{32}", nonce) and (pin is None or re.fullmatch(r"[0-9a-f]{64}", pin) and int(pin, 16)),
         "invalid nonce or recipient pin")
    if utc_epoch is None:
        utc_epoch = int(time.time())
    need(type(utc_epoch) is int and 1_700_000_000 <= utc_epoch <= 4_000_000_000, "invalid trusted host UTC timestamp")
    descriptor = json.dumps({"systemID": SYSTEM, "v0": {"path": "/dev/sda", "offset": 0, "size": SIZE, "sha256": DIGEST}})
    base_action = f'/pvn-probe -source /seal.json -readonly-block-v0 -verify-timeout {GUEST_VERIFY_MINUTES}m'
    action = (f'{base_action} -interface "$iface" -receiver {RECEIVER} -receiver-pin {pin} -timeout {GUEST_RUN_MINUTES}m'
              if pin is not None else f'{base_action} -verify-source-only -timeout {GUEST_VERIFY_MINUTES}m')
    if preview:
        need(pin is not None, "preview requires the receiver pin")
        action = action.replace(f"-timeout {GUEST_RUN_MINUTES}m", f"-preview-only -timeout {PREVIEW_MINUTES}m")
    net = (f'''/bin/busybox date -u -s @{utc_epoch}
now=$(/bin/busybox date -u +%s)
test "$now" -ge {utc_epoch} && test "$now" -le {utc_epoch + 30}
echo CLOUDOS_SEALED_SENDER_UTC:{nonce}:$now
iface=
for nic in /sys/class/net/*; do
  name=${{nic##*/}}
  [ "$name" = lo ] && continue
  test -z "$iface"
  iface=$name
done
test -n "$iface"
/bin/busybox ip addr add {SENDER}/24 dev "$iface"
/bin/busybox ip link set "$iface" up
for attempt in $(/bin/busybox seq 1 20); do
  test "$(cat "/sys/class/net/$iface/carrier" 2>/dev/null || true)" = 1 && break
  /bin/busybox sleep 1
done
test "$(cat "/sys/class/net/$iface/carrier")" = 1
test -z "$(/bin/busybox ip route show | /bin/busybox grep '^default ' || true)"
echo CLOUDOS_SEALED_SENDER_LAYOUT:{nonce}:readonly-sealed-extent,one-pvn-nic,no-default-route
''' if pin is not None else f'echo CLOUDOS_SEALED_SENDER_LAYOUT:{nonce}:readonly-sealed-extent,no-ip-configured\n')
    return f'''#!/bin/busybox sh
set -eux
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
finish() {{ status=$?; echo CLOUDOS_SEALED_SENDER_EXIT:{nonce}:$status; /bin/busybox poweroff -f; }}
trap finish EXIT
mkdir -p /dev /proc /sys
mount -t devtmpfs devtmpfs /dev
mount -t proc proc /proc
mount -t sysfs sysfs /sys
for kernel_module in mptspi sd_mod{' e1000' if pin is not None else ''}; do modprobe "$kernel_module"; done
for attempt in 1 2 3 4 5; do test -b /dev/sda && break; sleep 1; done
test -b /dev/sda
for disk in /sys/block/sd*; do test "$disk" = /sys/block/sda; done
test "$(cat /sys/block/sda/size)" = {SIZE // 512}
/bin/busybox blockdev --setro /dev/sda
test "$(cat /sys/block/sda/ro)" = 1
{net}
printf '%s\\n' '{descriptor}' > /seal.json
set +x
{action}
'''.encode("ascii")


def build_boot(folder, nonce, pin, preview=False):
    media = folder / "media"
    (media / "isolinux").mkdir(parents=True)
    for source, (name, digest) in BOOT.items():
        need(source.resolve() == source and source.stat().st_size <= 128 << 20, "unsafe boot input")
        data = source.read_bytes()
        need(hashlib.sha256(data).hexdigest() == digest, f"pinned boot asset differs: {source}")
        (media / name).write_bytes(data)
    program = folder / "sealed-sender"
    env = {**os.environ, "GOWORK": "off", "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0", "GOPROXY": "off", "GOSUMDB": "off"}
    subprocess.run(["go", "build", "-trimpath", "-o", program, "./integration/landist/sealed-sender"],
                   cwd=CORE, env=env, timeout=120, check=True)
    binary = program.read_bytes()
    need(binary.startswith(b"\x7fELF") and len(binary) < 32 << 20 and b"readonly-block-v0" in binary,
         "sealed-sender lacks its validated read-only block input option")
    with (media / "initrd").open("ab") as stream:
        stream.write(b"\0" * (-stream.tell() % 4))
        stream.write(gzip.compress(initrd_overlay(binary, sender_init(nonce, pin, preview)), mtime=0))
    (media / "isolinux/isolinux.cfg").write_text("SERIAL 0 115200\nDEFAULT qa\nPROMPT 0\nTIMEOUT 1\nLABEL qa\n"
        " KERNEL /linux\n APPEND initrd=/initrd console=ttyS0,115200 rdinit=/pvn-init quiet panic=0\n", encoding="ascii")
    subprocess.run([ISO_TOOL, "-quiet", "-J", "-r", "-b", "isolinux/isolinux.bin", "-c", "isolinux/boot.cat",
                    "-no-emul-boot", "-boot-load-size", "4", "-boot-info-table", "-o", folder / "probe.iso", media],
                   stdin=subprocess.DEVNULL, capture_output=True, timeout=35, check=True)


def run(pin, start, destination=None, budgets=None, preview=False):
    need(os.name == "nt" and ROOT.resolve() == ROOT, "requires an unredirected local Windows scratch root")
    need(readonly_block_sender_available(), "waiting for sealed-sender's validated -readonly-block-v0 support")
    receiver_drive = None
    if pin is not None and start:
        receiver_drive = receiver_ready(destination, preview_pin=pin if preview else None)
        if not preview:
            progress("receiver-budget-preflight", volumes=check_volume_budgets(budgets, receiver_drive, before_boot=True))
    if preview or pin is None or not start:
        need(shutil.disk_usage(SCRATCH).free >= FLOOR + BOOT_ALLOWANCE, "cannot preserve 20 GiB free after boot media")
    ROOT.mkdir(parents=True, exist_ok=True)
    import msvcrt

    lock_path = ROOT / "private-lan.lock"
    need(lock_path.resolve() == lock_path, "refusing redirected scratch lock")
    with lock_path.open("ab") as lock:
        msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        return locked_run(pin, start, destination, budgets, receiver_drive, preview)


def locked_run(pin, start, destination, budgets, receiver_drive, preview):
    nonce = secrets.token_hex(16)
    folder = ROOT / ("sealed-sender-" + nonce)
    base = approved_source()
    folder.mkdir()
    vmx = folder / "sealed-sender.vmx"
    if not start:
        build_boot(folder, nonce, pin, preview)
        print(json.dumps({"bootISO": str(folder / "probe.iso"), "pvnID": SEGMENT, "receiver": RECEIVER,
                          "poweredOn": False, "v0Sha256": DIGEST}), flush=True)
        return
    with deny_host_writes(base):
        need(approved_source() == base, "source changed before guard")
        subprocess.run([sys.executable, "-B", __file__, "--verify-source-only"], cwd=REPO,
                       stdin=subprocess.DEVNULL, timeout=HOST_HASH_SECONDS, check=True)
        build_boot(folder, nonce, pin, preview)
        if pin is not None:
            need(receiver_ready(destination, preview_pin=pin if preview else None) == receiver_drive, "receiver VMX changed before boot")
            if not preview:
                progress("receiver-budget-before-boot", volumes=check_volume_budgets(budgets, receiver_drive))
        extent = folder / "source.vmdk"
        descriptor = flat_vmdk(base)
        extent.write_text(descriptor, encoding="ascii")
        config = sender_vmx(network=pin is not None)
        vmx.write_text(config, encoding="ascii")
        print(json.dumps({"vmx": str(vmx), "serial": str(folder / "serial.log"), "pvnID": SEGMENT,
                          "receiver": RECEIVER if pin is not None else None, "phase": "starting", "v0Sha256": DIGEST}), flush=True)
        need(vmx.resolve() == vmx and vmx.read_text(encoding="ascii") == config and
             extent.resolve() == extent and extent.read_text(encoding="ascii") == descriptor, "refusing non-owned sender VMX or extent")
        running = inventory()
        need(not any(Path(path).is_relative_to(Path(os.path.normcase(ROOT))) for path in running),
             "another private-LAN harness VM is running")
        vmx_key = os.path.normcase(vmx)
        try:
            vmrun("start", vmx, "nogui")
            minutes = PREVIEW_MINUTES if preview else GUEST_RUN_MINUTES if pin is not None else GUEST_VERIFY_MINUTES
            deadline = time.monotonic() + (minutes + 1) * 60
            serial_path = folder / "serial.log"
            log_deadline = min(deadline, time.monotonic() + 45)
            while not serial_path.is_file() and time.monotonic() < log_deadline:
                time.sleep(0.1)
            with serial_path.open("rb") as serial:
                budget_tick = 0
                reads = GuestReadBudget()
                offering = False
                while time.monotonic() < deadline:
                    now = time.monotonic()
                    if now >= budget_tick:
                        if pin is not None and not preview:
                            check_volume_budgets(budgets, receiver_drive, during_run=offering)
                        else:
                            need(shutil.disk_usage(SCRATCH).free >= FLOOR, "sender scratch reached the host storage floor")
                        budget_tick = now + 1
                        reads.check(now)
                    if serial.tell() >= 4 << 20:
                        raise RuntimeError("serial log exceeded its limit")
                    mark = serial.tell()
                    line = serial.readline(8192)
                    if not line.endswith(b"\n"):
                        serial.seek(mark)
                        time.sleep(0.25)
                        continue
                    print(line.decode("utf-8", errors="replace").rstrip(), flush=True)
                    reads.observe(line, now)
                    if not offering and pin is not None and (b'"phase":"pairing"' in line or b'"phase":"sending"' in line):
                        offering = True
                    if line.startswith(f"CLOUDOS_SEALED_SENDER_EXIT:{nonce}:".encode()):
                        need(line.strip().endswith(b":0"), "sealed sender did not complete")
                        if pin is not None:
                            verify_backing(vmx.with_name("vmware.log"), SEGMENT)
                        return
                raise TimeoutError("sealed sender exceeded its run budget")
        finally:
            if vmx_key in inventory():
                try:
                    vmrun("stop", vmx, "hard")
                except subprocess.CalledProcessError:
                    if vmx_key in inventory():
                        raise
            after = inventory()
            need(vmx_key not in after, "sender stop/inventory verification failed")


def source_check():
    need(os.name == "nt", "requires Windows host write denial")
    base = approved_source()
    start = time.monotonic()
    with deny_host_writes(base):
        need(approved_source() == base, "source changed before guard")
        verify_reference_bytes(base)
    print(json.dumps({"path": str(base), "verifiedBytes": SIZE, "sha256": DIGEST,
                      "elapsedSeconds": round(time.monotonic() - start, 2), "hostWriteAndDeleteDenied": True,
                      "nextRequiresReadonlyBlockFlag": not readonly_block_sender_available()}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--receiver-pin", help="Full fingerprint read from the isolated receiver console")
    parser.add_argument("--verify-source-only", action="store_true", help="Check the final V0, without building or starting VMware guests")
    parser.add_argument("--check-readonly-guest", action="store_true", help="Read and verify the extent in a new guest; do not configure IP or send")
    parser.add_argument("--start-private-sender", action="store_true", help="Power on the newly created sender; keep the guard for the whole run")
    parser.add_argument("--start-preview-only", action="store_true", help="Open one pinned V0 preview invitation; no image data or Accept")
    parser.add_argument("--check-receiver-budget", action="store_true", help="Check the running receiver VMX and current per-volume headroom without hashing or starting a guest")
    parser.add_argument("--receiver-vmx", type=Path, help="E's running dedicated scratch receiver VMX on the reserved PVN")
    parser.add_argument("--receiver-budget-confirmed", action="store_true", help="Attest E has approved the per-volume worst-case report for this receiver, without compression credit")
    parser.add_argument("--receiver-volume-budget", action="append", default=[], metavar="DRIVE:/,GROWTH_BYTES,FLOOR_BYTES",
                        help="Repeat for every writable receiver backing volume in E's approved report")
    args = parser.parse_args()
    try:
        has_budget = args.receiver_budget_confirmed or bool(args.receiver_volume_budget)
        need(sum((args.start_private_sender, args.start_preview_only, args.verify_source_only, args.check_readonly_guest, args.check_receiver_budget)) <= 1,
             "choose exactly one launch or check mode")
        if args.start_preview_only:
            need(not has_budget and args.receiver_vmx is not None and args.receiver_pin is not None and
                 re.fullmatch(r"[0-9a-f]{64}", args.receiver_pin) and int(args.receiver_pin, 16),
                 "preview requires the dedicated running receiver VMX and fresh full pin; do not pass a transfer budget")
            run(args.receiver_pin, True, args.receiver_vmx, preview=True)
        elif args.check_receiver_budget:
            need(not args.start_private_sender and not args.verify_source_only and not args.check_readonly_guest and args.receiver_pin is None,
                 "receiver budget preflight does not take a pin, hash, or start VMware")
            budgets = parse_volume_budgets(args.receiver_volume_budget)
            progress("receiver-budget-preflight", volumes=check_volume_budgets(budgets, receiver_ready(args.receiver_vmx), before_boot=True))
        elif args.verify_source_only:
            need(not has_budget and args.receiver_vmx is None, "source-only check does not take receiver budget arguments")
            need(not args.receiver_pin and not args.start_private_sender and not args.check_readonly_guest,
                 "source-only mode never takes a pin or starts VMware")
            source_check()
        elif args.check_readonly_guest:
            need(not has_budget and args.receiver_vmx is None, "guest-only check does not take receiver budget arguments")
            need(not args.receiver_pin and not args.start_private_sender, "read-only check never takes a pin or starts the sender")
            run(None, True)
        else:
            need(args.receiver_pin is not None and re.fullmatch(r"[0-9a-f]{64}", args.receiver_pin) and int(args.receiver_pin, 16),
                 "enter the full operator-confirmed receiver pin")
            if args.start_private_sender:
                need(args.receiver_vmx is not None and args.receiver_budget_confirmed,
                     "keep V0 on HOLD until E confirms the per-volume report and the exact dedicated receiver VMX")
                budgets = parse_volume_budgets(args.receiver_volume_budget)
            else:
                need(not has_budget and args.receiver_vmx is None, "an actual launch is required for receiver budget arguments")
                budgets = None
            run(args.receiver_pin, args.start_private_sender, args.receiver_vmx, budgets)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()

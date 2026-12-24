"""Run two disposable Linux probes on one fresh VMware PVN; no host-side network traffic."""

import argparse
import gzip
import hashlib
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import time
from pathlib import Path

from landist_vmware import SCRATCH, VMRUN, run_command, running_vms


REPO = Path(__file__).resolve().parents[2]
CORE = REPO / "cloudos/core"
ROOT = SCRATCH / "private-lan"
ISO_TOOL = VMRUN.with_name("mkisofs.exe")
FIXTURE = SCRATCH / "linux-race-10c8bca0b6634a23a7985884bc3bfe80" / "iso"
PINNED = {
    "linux": "d8808aa4ca188560da1e6d749dcb930c87a5fd8b11ebff1f3fa6d728af35203d",
    "initrd.gz": "640e9ca71108059f4e819e9047278cb607a86cad27501ba19733e15247b7a9cb",
    "isolinux/isolinux.bin": "4268efb5e3cd0686ff0a0d32269dc6d908229d9333d0f2792e3508a34383c76b",
    "isolinux/ldlinux.c32": "26cbd44c3a3dacbf3971cfbc04db539da07767fa00797f505044e2f68dcfae89",
}
PREFIX = "CLOUDOS_PRIVATE_LAN:"
MAX_SERIAL = 256 << 10
SENDER = "198.18.42.11"
RECEIVER = "198.18.42.12"
ROLES = {"sender": SENDER, "receiver": RECEIVER}


def need(value, message):
    if not value:
        raise RuntimeError(message)


def vmx_text(role, segment):
    need(role in ROLES and re.fullmatch(r"(?:[0-9a-f]{2} ){7}[0-9a-f]{2}-(?:[0-9a-f]{2} ){7}[0-9a-f]{2}", segment),
         "unexpected role or PVN identity")
    return "\n".join((
        '.encoding = "UTF-8"', 'config.version = "8"', 'virtualHW.version = "17"',
        f'displayName = "CloudOS private LAN probe {role}"', 'guestOS = "otherlinux-64"', 'firmware = "bios"',
        'memsize = "2048"', 'numvcpus = "1"', 'bios.bootOrder = "cdrom"',
        'ide1:0.present = "TRUE"', 'ide1:0.deviceType = "cdrom-image"',
        'ide1:0.fileName = "probe.iso"', 'ide1:0.startConnected = "TRUE"',
        'serial0.present = "TRUE"', 'serial0.fileType = "file"',
        'serial0.fileName = "serial.log"', 'serial0.startConnected = "TRUE"', 'serial0.yieldOnMsrRead = "TRUE"',
        'ethernet0.present = "TRUE"', 'ethernet0.startConnected = "TRUE"', 'ethernet0.virtualDev = "e1000"',
        'ethernet0.addressType = "generated"', 'ethernet0.connectionType = "pvn"', f'ethernet0.pvnID = "{segment}"',
        'sharedFolder.maxNum = "0"', 'isolation.tools.hgfs.disable = "TRUE"', 'floppy0.present = "FALSE"',
        'usb.present = "FALSE"', 'sound.present = "FALSE"', 'uuid.action = "create"', 'mainMem.useNamedFile = "FALSE"',
    )) + "\n"


def initrd_overlay(probe, script):
    return newc((("pvn-probe", 0o100755, probe), ("pvn-init", 0o100755, script)))


def newc(entries):
    archive = bytearray()
    for index, (name, mode, data) in enumerate((*entries, ("TRAILER!!!", 0, b"")), 90001):
        label = name.encode() + b"\0"
        archive += b"070701" + "".join(f"{field:08x}" for field in
            (index, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(label), 0)).encode() + label
        archive += b"\0" * (-len(archive) % 4) + data
        archive += b"\0" * (-len(archive) % 4)
    return bytes(archive)


def init_script(role, nonce):
    need(role in ROLES and re.fullmatch(r"[0-9a-f]{32}", nonce), "invalid probe parameters")
    return f'''#!/bin/busybox sh
set -eux
bb() {{ /bin/busybox "$@"; }}
finish() {{ status=$?; echo CLOUDOS_PRIVATE_EXIT:{nonce}:$status; bb poweroff -f; }}
trap finish EXIT
bb mkdir -p /dev /proc /sys
bb mount -t devtmpfs devtmpfs /dev
bb mount -t proc proc /proc
bb mount -t sysfs sysfs /sys
for target in /sys/block/*; do
  [ -e "$target" ] || continue
  case "$target" in /sys/block/sr0|/sys/block/loop*|/sys/block/ram*) ;; *) echo "unexpected-block-device:$target"; exit 1 ;; esac
done
/sbin/modprobe e1000
bb sleep 1
set -- /sys/class/net/*
iface=
for link in "$@"; do
  name=${{link##*/}}
  [ "$name" = lo ] && continue
  [ -z "$iface" ] || exit 1
  iface=$name
done
test -n "$iface"
bb ip link set lo up
bb ip addr add {ROLES[role]}/24 dev "$iface"
bb ip link set "$iface" up
test -z "$(bb ip route show | bb grep '^default ' || true)"
test "$(bb cat "/sys/class/net/$iface/carrier")" = 1
echo CLOUDOS_PRIVATE_LAYOUT:{nonce}:one-nic,no-default-route,no-disk
/pvn-probe {role} {nonce} "$iface"
'''.encode("ascii")


def read_evidence(path, nonce):
    try:
        with path.open("rb") as source:
            data = source.read(MAX_SERIAL + 1)
    except FileNotFoundError:
        return []
    need(len(data) <= MAX_SERIAL, "COM1 output exceeded its limit")
    records = []
    for line in data.split(b"\n")[:-1]:
        if line.startswith(PREFIX.encode()):
            record = json.loads(line[len(PREFIX):])
            if record.get("nonce") == nonce:
                records.append(record)
        elif line.startswith(f"CLOUDOS_PRIVATE_LAYOUT:{nonce}:".encode()):
            records.append({"event": "layout", "value": line.decode().strip().split(":", 2)[2]})
        elif line.startswith(f"CLOUDOS_PRIVATE_EXIT:{nonce}:".encode()):
            records.append({"event": "exit", "status": int(line.split(b":")[-1])})
    return records


def wait_serial(path, nonce, event, deadline):
    while time.monotonic() < deadline:
        records = read_evidence(path, nonce)
        for record in records:
            need(record["event"] != "error" and not (record["event"] == "exit" and record["status"] != 0),
                 f"guest probe failed: {record}; {path}")
        if any(record["event"] == event for record in records):
            return records
        time.sleep(0.1)
    raise TimeoutError(f"guest {event} not observed: {path}")


def fixture_bytes(fixture):
    result = {}
    for relative, expected in PINNED.items():
        source = fixture / relative
        need(source.resolve() == source and source.is_file(), f"missing or redirected pinned asset: {source}")
        with source.open("rb") as stream:
            data = stream.read((128 << 20) + 1)
        need(len(data) <= 128 << 20 and hashlib.sha256(data).hexdigest() == expected,
             f"pinned boot asset differs: {source}")
        result[relative] = data
    return result


def build_guests(attempt, fixture, nonce):
    assets = fixture_bytes(fixture)
    program = attempt / "privateprobe"
    env = {**os.environ, "GOWORK": "off", "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0", "GOPROXY": "off", "GOSUMDB": "off"}
    subprocess.run(["go", "build", "-trimpath", "-o", program, "./integration/landist/privateprobe"],
                   cwd=CORE, env=env, timeout=85, check=True)
    binary = program.read_bytes()
    need(binary.startswith(b"\x7fELF") and len(binary) < 16 << 20, "unexpected Linux probe binary")
    segment = bytes.fromhex(nonce[:16]).hex(" ") + "-" + bytes.fromhex(nonce[16:]).hex(" ")
    guests = {}
    for role in ROLES:
        folder = attempt / role
        media = folder / "media"
        (media / "isolinux").mkdir(parents=True)
        for relative, data in assets.items():
            (media / relative).write_bytes(data)
        with (media / "initrd.gz").open("ab") as stream:
            stream.write(b"\0" * (-len(assets["initrd.gz"]) % 4))
            stream.write(gzip.compress(initrd_overlay(binary, init_script(role, nonce)), mtime=0))
        (media / "isolinux/isolinux.cfg").write_text("SERIAL 0 115200\nDEFAULT qa\nPROMPT 0\nTIMEOUT 1\nLABEL qa\n"
            " KERNEL /linux\n APPEND initrd=/initrd.gz console=ttyS0,115200 rdinit=/pvn-init quiet panic=-1\n", encoding="ascii")
        subprocess.run([ISO_TOOL, "-quiet", "-J", "-r", "-b", "isolinux/isolinux.bin", "-c", "isolinux/boot.cat",
                        "-no-emul-boot", "-boot-load-size", "4", "-boot-info-table", "-o", folder / "probe.iso", media],
                       stdin=subprocess.DEVNULL, capture_output=True, timeout=25, check=True)
        vmx = folder / "probe.vmx"
        with vmx.open("x", encoding="ascii") as stream:
            stream.write(vmx_text(role, segment))
        guests[role] = vmx
    return guests, segment, hashlib.sha256(binary).hexdigest()


def verify_path(attempt, vmx, role):
    need(role in ROLES and vmx == attempt / role / "probe.vmx" and vmx.resolve() == vmx
         and attempt.parent == ROOT and re.fullmatch(r"probe-[0-9a-f]{32}", attempt.name),
         "refusing non-owned VMX")


def record_named(rows, name):
    records = [row for row in rows if row["event"] == name]
    need(len(records) == 1, f"ambiguous or missing {name} marker")
    return records[0]


def proof(rows):
    sender, receiver = rows["sender"], rows["receiver"]
    for role, events in rows.items():
        need(record_named(events, "layout")["value"] == "one-nic,no-default-route,no-disk", "guest isolation not observed")
        need(record_named(events, "exit")["status"] == 0, "guest did not exit successfully")
        need(record_named(events, "ready")["peer"]["address"] == ROLES[role] + ":45836", "guest did not bind its private IPv4")
        need(record_named(events, "ready")["interface"] != "lo", "unexpected loopback")
    send = record_named(sender, "ready")["peer"]
    receive = record_named(receiver, "ready")["peer"]
    need(send["pin"] != receive["pin"], "probes share identity")
    for name in ("discovered", "probed", "accepted", "receipt"):
        need(record_named(sender, name)["peer"] == receive, f"wrong pinned peer in {name}")
    accepted, responded = record_named(sender, "accepted"), record_named(receiver, "responded")
    need(responded["invitation"] == accepted["invitation"] and responded["peer"] == send, "invite evidence differs")
    verified, receipt = record_named(receiver, "verified"), record_named(sender, "receipt")
    need(verified["sha256"] == receipt["sha256"] and verified["bytes"] > 0, "receipt did not attest fixture content")


def verify_backing(path, segment):
    with path.open("rb") as stream:
        log = stream.read((2 << 20) + 1)
    need(len(log) <= 2 << 20, f"VMware log exceeded audit limit: {path}")
    need(b'ethernet0.connectionType = "pvn"' in log and f'ethernet0.pvnID = "{segment}"'.encode() in log
         and b"MACVNetConnectToNetwork 'Ethernet0' notify available" in log
         and b"msg.mac.badPVN" not in log and b"msg.device.startdisconnected" not in log,
         f"VMware did not attest selected PVN attachment: {path}")


def smoke(fixture):
    need(os.name == "nt" and ROOT.resolve() == ROOT, "requires a local, unredirected Windows scratch root")
    need(shutil.disk_usage(SCRATCH.parent).free >= 4 << 30, "insufficient space for two boot-only probes")
    need(VMRUN.is_file() and ISO_TOOL.is_file(), "VMware CLI tools are required")
    ROOT.mkdir(parents=True, exist_ok=True)
    import msvcrt

    lock_path = ROOT / "private-lan.lock"
    need(lock_path.resolve() == lock_path, "refusing redirected scratch lock")
    with lock_path.open("ab") as lock:
        msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        return locked_smoke(fixture)


def locked_smoke(fixture):
    nonce = secrets.token_hex(16)
    attempt = ROOT / ("probe-" + nonce)
    attempt.mkdir()

    def vmrun(*args):
        return run_command([VMRUN, "-T", "ws", *args], timeout=16)

    def inventory():
        return running_vms(vmrun("list"))

    guests, segment, binary_hash = build_guests(attempt, fixture, nonce)
    baseline = inventory()
    need(not any(Path(path).is_relative_to(Path(os.path.normcase(ROOT))) for path in baseline),
         "another private-LAN harness guest is already running")
    touched = []
    start = time.monotonic()
    try:
        for role in ("receiver", "sender"):
            vmx = guests[role]
            verify_path(attempt, vmx, role)
            need(vmx.read_text(encoding="ascii") == vmx_text(role, segment), "VMX differs from isolated template")
            touched.append(role)
            vmrun("start", vmx, "nogui")
            wait_serial(vmx.with_name("serial.log"), nonce, "ready", time.monotonic() + 16)
        deadline = time.monotonic() + 22
        rows = {role: wait_serial(vmx.with_name("serial.log"), nonce, "exit", deadline) for role, vmx in guests.items()}
        proof(rows)
        for vmx in guests.values():
            verify_backing(vmx.with_name("vmware.log"), segment)
    finally:
        for role in reversed(touched):
            vmx = guests[role]
            verify_path(attempt, vmx, role)
            if os.path.normcase(vmx) in inventory():
                try:
                    vmrun("stop", vmx, "hard")
                except subprocess.CalledProcessError:
                    if os.path.normcase(vmx) in inventory():
                        raise
        remaining = inventory()
        need(all(os.path.normcase(vmx) not in remaining for vmx in guests.values()), "private guest still running")
        need(baseline <= remaining, "an unrelated running VM disappeared during the trial")
    report = {"classification": "diskless-private-pvn-go-transport-not-native-install", "elapsedSeconds": round(time.monotonic() - start, 2),
              "pvnID": segment, "events": rows, "existingVMsBefore": len(baseline), "existingVMsPreserved": True,
              "vmwarePVNAttachmentVerified": True,
              "probeBinarySHA256": binary_hash, "fixtureSHA256": PINNED, "scratch": str(attempt)}
    (attempt / "result.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run-two-diskless-probes", action="store_true", required=True)
    parser.add_argument("--fixture", type=Path, default=FIXTURE, help="A's pinned diskless ISO input directory")
    args = parser.parse_args()
    try:
        print(json.dumps(smoke(args.fixture.absolute()), indent=2))
    except (ValueError, OSError, RuntimeError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()

"""Install one pinned LAN candidate onto an offline, host-write-guarded VMware child."""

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
import uuid
from contextlib import contextmanager
from ctypes import wintypes
from pathlib import Path

from landist_windows_smoke import ROOT, SOURCE, bound_gpt, inventory, require, vmrun, windows_vmx


REPO = Path(__file__).resolve().parents[2]
RC = Path("E:/CloudOS-Landist-RC-20261205/RC1/CloudOS-Landist-RC1-candidate-01-registered")
PACKAGE = "10b8635502bc5fe1628b8f4a46144b45286c7d451c9a6fab34418c3d6862252f"
TARGET_P3_UUID = "49252604-1820-4551-a202-000000000003"
FINAL_PACKAGE = "dea80b741c88efd062eab770c511279896fbde0571bf0a9e5daef2c690f12e3e"
PARENT = SOURCE / "original-ltsc.vmdk"
PHOTOS = Path(os.environ.get("CLOUDOS_DOCS_DIR", "E:/CloudOS-docs")) / "qa"
QEMU = REPO / ".tmp/layerboot-tools/qemu/qemu-img.exe"
ISO = Path("D:/VMWare/mkisofs.exe")
LIVE = Path("E:/CloudOS-LTSC-Native-20261204-1600/menu-input/live")
ISOLINUX = Path("E:/CloudOS-Landist-QA/linux-race-10c8bca0b6634a23a7985884bc3bfe80/iso/isolinux")
VERSION = "6.1.0-57-amd64"
MIN_FREE = 35 << 30
MAX_CHILD = 2 << 30


@contextmanager
def guarded_parent():
    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    create = kernel.CreateFileW
    create.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p,
                       wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE)
    create.restype = wintypes.HANDLE
    kernel.CloseHandle.argtypes = (wintypes.HANDLE,)
    invalid = ctypes.c_void_p(-1).value
    guard = create(str(PARENT), 0x80000000, 1, None, 3, 0x80, None)
    if guard == invalid:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        for access in (0x40000000, 0x00010000):
            handle = create(str(PARENT), access, 7, None, 3, 0x80, None)
            if handle != invalid:
                kernel.CloseHandle(handle)
                raise ValueError("Backup write or delete open was not blocked")
            require(ctypes.get_last_error() == 32, "Expected NTFS sharing violation for backup write/delete open")
        yield
    finally:
        kernel.CloseHandle(guard)


def newc(entries):
    result = bytearray()
    for index, (name, mode, body) in enumerate([*entries, ("TRAILER!!!", 0, b"")], 10000):
        label = name.encode("ascii") + b"\0"
        values = (index, mode, 0, 0, 1, 0, len(body), 0, 0, 0, 0, len(label), 0)
        result += b"070701" + "".join(f"{number:08x}" for number in values).encode("ascii") + label
        result += b"\0" * (-len(result) % 4)
        result += body
        result += b"\0" * (-len(result) % 4)
    return bytes(result)


def installer(nonce, profile_hash, fsid, p3part, bios_uuid, package_hash):
    return f'''#!/bin/busybox sh
set -eux
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
finish() {{ status=$?; echo LANDIST_RC_INSTALL_EXIT:{nonce}:$status; sync; /usr/bin/busybox poweroff -f; }}
trap finish EXIT
mkdir -p /dev /proc /sys
mount -t devtmpfs devtmpfs /dev
mount -t proc proc /proc
mount -t sysfs sysfs /sys
for module in ahci sd_mod ext4; do modprobe "$module"; done
for attempt in 1 2 3 4 5; do test -b /dev/sda3 && break; sleep 1; done
test -b /dev/sda3
test ! -b /dev/sdb
test "$(tr A-Z a-z </sys/class/dmi/id/product_uuid)" = '{bios_uuid}'
test "$(blkid -s PARTUUID -o value /dev/sda3)" = '{p3part}'
test "$(blkid -s UUID -o value /dev/sda3)" = '{fsid}'
mkdir /target
mount -t ext4 -o ro,noload /dev/sda3 /target
cd /target
test -f var/lib/cloudos-factory-native/seal.json
test -f var/lib/cloudos-factory-native/baseline-catalog.json
test -f var/lib/cloudos-factory-native/baseline-catalog.key
sha256sum var/lib/cloudos-factory-native/seal.json var/lib/cloudos-factory-native/baseline-catalog.json var/lib/cloudos-factory-native/baseline-catalog.key > /prior-catalog
echo '{profile_hash}  etc/tci/factory-native.json' | sha256sum -c -
echo '{package_hash}  /lan-rc.tar.gz' | sha256sum -c -
cd /
umount /target
mount -t ext4 -o rw,nosuid,nodev /dev/sda3 /target
cd /target
while read -r digest path; do
    test -n "$digest"
    test -d "${{path%/*}}"
    tar --numeric-owner -xzf /lan-rc.tar.gz "$path"
done < /lan-rc-inputs
sha256sum -c /lan-rc-inputs
sha256sum -c /prior-catalog
sync
cd /
umount /target
mount -t ext4 -o ro,noload /dev/sda3 /target
cd /target
sha256sum -c /lan-rc-inputs
cd /
umount /target
echo 'LANDIST_RC_P3_VERIFIED:{nonce}:{package_hash}'
'''.encode("ascii")


def candidate_snapshot(rc=RC, package_hash=PACKAGE, target_bound=False):
    require(re.fullmatch(r"[0-9a-f]{64}", package_hash) is not None, "Invalid candidate SHA-256")
    verifier = [os.sys.executable, "-B", REPO / "cloudos/builder/gui-native-media/package.py", "verify", rc]
    if target_bound:
        verifier.extend(["--expected-p3-uuid", TARGET_P3_UUID])
    run = subprocess.run(verifier,
                         timeout=25, check=True, capture_output=True, text=True)
    print(run.stdout.strip(), flush=True)
    package = (rc / "p3-update.tar.gz").read_bytes()
    require(len(package) < 20 << 20 and hashlib.sha256(package).hexdigest() == package_hash, "Unexpected RC archive")
    manifest = json.loads((rc / "manifest.json").read_bytes())
    require(manifest["type"] == "product" and manifest["systemId"] == "win10-ltsc" and manifest["qaProbe"] is None,
            "Wrong RC classification")
    if target_bound:
        require(manifest.get("installScope") == "p3-only" and manifest.get("rootFilesystemUuid") == TARGET_P3_UUID,
                "Manifest lacks exact observed P3 binding")
    checks = manifest["inputs"]
    require(all(re.fullmatch(r"[0-9a-f]{64}", digest) and re.fullmatch(r"[a-zA-Z0-9_./-]+", path)
                and not path.startswith("/") and ".." not in path.split("/") for path, digest in checks.items()),
            "Unexpected archive digest or path")
    inputs = "".join(f"{digest}  {path}\n" for path, digest in checks.items()).encode("ascii")
    return package, manifest, inputs


def build_iso(folder, package, manifest, inputs, nonce, bios_uuid, package_hash, media_name):
    source = folder / media_name.removesuffix(".iso")
    (source / "isolinux").mkdir(parents=True)
    for basename in ("isolinux.bin", "ldlinux.c32"):
        shutil.copyfile(ISOLINUX / basename, source / "isolinux" / basename)
    (source / "isolinux/isolinux.cfg").write_text("SERIAL 0 115200\nDEFAULT rc\nPROMPT 0\nTIMEOUT 1\nLABEL rc\n"
        " KERNEL /linux\n APPEND initrd=/initrd.img console=ttyS0,115200 rdinit=/rc-install quiet panic=5\n", encoding="ascii")
    initial = (LIVE / f"initrd.img-{VERSION}").read_bytes()
    kernel = (LIVE / f"vmlinuz-{VERSION}").read_bytes()
    require(hashlib.sha256(initial).hexdigest() == "5d001d840f6bd573da5b36a1c3417e2a6b58bc63ad8bd7d5dfe5e644a3005a59"
            and hashlib.sha256(kernel).hexdigest() == "85667e6c72245133bd7e3e80bac7d16b26fda15c0a3c68faa4b713850ea526cd",
            "Unexpected Linux rescue media")
    script = installer(nonce, manifest["inputs"]["etc/tci/factory-native.json"], manifest["rootFilesystemUuid"],
                       "413e42ad-1124-4fd1-b24a-0b71a4381808", bios_uuid, package_hash)
    archive = newc([("rc-install", 0o100755, script), ("lan-rc.tar.gz", 0o100400, package), ("lan-rc-inputs", 0o100400, inputs)])
    (source / "linux").write_bytes(kernel)
    (source / "initrd.img").write_bytes(initial + b"\0" * (-len(initial) % 4) + gzip.compress(archive, mtime=0))
    subprocess.run([ISO, "-quiet", "-J", "-r", "-b", "isolinux/isolinux.bin", "-c", "isolinux/boot.cat",
                    "-no-emul-boot", "-boot-load-size", "4", "-boot-info-table", "-o", folder / media_name, source],
                   timeout=30, check=True, capture_output=True)


def stop_copy(vmx):
    if os.path.normcase(vmx) in inventory():
        vmrun("stop", vmx, "hard")
    require(os.path.normcase(vmx) not in inventory(), "Isolated child did not stop")


def attempt(attempt_id, rc=RC, package_hash=PACKAGE, target_bound=False):
    require(os.name == "nt" and ROOT.resolve() == ROOT and SOURCE.resolve() == SOURCE and PARENT.resolve() == PARENT,
            "Unexpected scratch or backup redirection")
    require(not list(SOURCE.glob("*.lck")) and not list(SOURCE.glob("*.vmss")), "Cold backup is locked or suspended")
    require(shutil.disk_usage(ROOT).free >= MIN_FREE + MAX_CHILD, "Insufficient scratch headroom")
    baseline = inventory()
    require(not any(Path(path).is_relative_to(Path(os.path.normcase(ROOT))) for path in baseline), "Another QA VM is running")
    package, manifest, inputs = candidate_snapshot(rc, package_hash, target_bound)
    parent_stat = PARENT.stat()
    require(re.fullmatch(r"[1-3]", attempt_id), "Invalid bounded attempt number")
    folder = ROOT / f"rc1-candidate-01-p3-{attempt_id}"
    if target_bound:
        child_bytes = (folder / "rc1-child.vmdk").stat().st_size
        old_serial = folder / "serial-p3-targeted.log"
        retry_safe = (child_bytes == 16908288 and old_serial.is_file()
                      and "tar: unrecognized option '--no-overwrite-dir'" in old_serial.read_text(encoding="ascii", errors="replace"))
        upgrade_safe = False
        if package_hash == FINAL_PACKAGE:
            installation = json.loads((PHOTOS / "landist-rc-p3-targeted-e63c780bda5634d3985ab0a2.json").read_bytes())
            migrations = [json.loads(path.read_bytes()) for path in PHOTOS.glob("landist-rc2-migrate-*.json")]
            upgrade_safe = (installation["verifiedP3"] and Path(installation["scratch"]) == folder
                            and any(record["migrated"] and record["packageSha256"] == installation["packageSha256"] for record in migrations)
                            and 16842752 <= child_bytes <= MAX_CHILD)
        require(folder.resolve() == folder and (child_bytes == 16842752 or retry_safe or upgrade_safe)
                and not list(folder.glob("*.lck")) and not list(folder.glob("*.vmss")), "Existing child is not verified and stopped")
    else:
        folder.mkdir()
    nonce = secrets.token_hex(12)
    bios = re.search(r'^uuid\.bios = "([0-9a-f -]{47})"$', (SOURCE / "CloudOS-Logo-Measurement.vmx").read_text(encoding="utf-8"), re.M)
    require(bios is not None, "Backup VMX has no unique BIOS UUID")
    bios_uuid = str(uuid.UUID(bytes_le=bytes.fromhex(bios[1].replace("-", " "))))
    require(bios_uuid == "60184d56-1224-4004-8b00-182020261204", "Candidate firmware binding changed")
    tag = f"targeted-{nonce}" if target_bound else "preflight"
    media_name = f"install-{tag}.iso"
    build_iso(folder, package, manifest, inputs, nonce, bios_uuid, package_hash, media_name)
    vmx = folder / "rc1.vmx"
    child = folder / "rc1-child.vmdk"
    settings = windows_vmx().replace('"ltsc.vmdk"', '"rc1-child.vmdk"').replace('"independent-nonpersistent"', '"independent-persistent"')
    settings = settings.replace('uuid.action = "create"', bios[0] + '\nuuid.action = "keep"')
    settings = settings.replace('"CloudOS LAN QA Offline LTSC Copy"', '"CloudOS LAN RC1 isolated P3"')
    bios_settings = settings.replace('firmware = "efi"', 'firmware = "bios"') + '\n'.join((
        'ide0:0.present = "TRUE"', 'ide0:0.deviceType = "cdrom-image"', f'ide0:0.fileName = "{media_name}"',
        'ide0:0.startConnected = "TRUE"', 'bios.bootOrder = "cdrom"', ''))
    serial_name = f"serial-{tag}.log"
    bios_settings = bios_settings.replace('serial0.fileName = "serial.log"', f'serial0.fileName = "{serial_name}"')
    vmx.write_text(bios_settings, encoding="ascii")
    with guarded_parent():
        with PARENT.open("rb") as reader:
            bound_gpt(reader)
        if target_bound:
            probe = subprocess.run([QEMU, "info", "--output=json", "--backing-chain", child],
                                   timeout=20, check=True, capture_output=True)
            chain = json.loads(probe.stdout)
            require(len(chain) == 2 and Path(chain[0]["filename"]) == child and Path(chain[1]["filename"]) == PARENT
                    and all(item["format"] == "vmdk" for item in chain), "Unexpected VMware parent chain")
        else:
            subprocess.run([QEMU, "create", "-f", "vmdk", "-F", "vmdk", "-b", PARENT, child],
                           timeout=20, check=True, capture_output=True)
        started = time.monotonic()
        observed = ""
        try:
            vmrun("start", vmx, "nogui")
            while time.monotonic() < started + 90:
                require(child.stat().st_size <= MAX_CHILD and shutil.disk_usage(folder).free >= MIN_FREE, "Child budget exceeded")
                serial = folder / serial_name
                if serial.exists():
                    with serial.open("rb") as reader:
                        observed = reader.read((128 << 10) + 1).decode("ascii", "replace")
                    require(len(observed) <= 128 << 10, "Serial output exceeded 128 KiB")
                if re.search(rf"^LANDIST_RC_INSTALL_EXIT:{nonce}:[0-9]+\r?$", observed, re.M):
                    break
                time.sleep(0.25)
        finally:
            stop_copy(vmx)
        after = inventory()
        require(baseline.issubset(after), "Protected running VMs changed")
        result = {"packageSha256": package_hash, "firmwareUuid": bios_uuid, "parentWriteDeny": True,
                  "before": sorted(baseline), "after": sorted(after), "scratch": str(folder), "serial": observed[-16000:]}
        require(PARENT.stat().st_size == parent_stat.st_size and PARENT.stat().st_mtime_ns == parent_stat.st_mtime_ns,
                "Cold backup metadata changed")
        success = (f"LANDIST_RC_P3_VERIFIED:{nonce}:{package_hash}" in observed and f"LANDIST_RC_INSTALL_EXIT:{nonce}:0" in observed)
        result["verifiedP3"] = success
        evidence_name = f"landist-rc-p3-{tag}.json" if target_bound else f"landist-rc1-p3-{attempt_id}.json"
        (PHOTOS / evidence_name).write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
        require(success, f"Isolated P3 failed; see {folder / serial_name}")
        (folder / "boot.nvram").write_bytes((SOURCE / "measure.nvram").read_bytes())
        vmx.write_text(settings, encoding="ascii")
        return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--attempt-candidate-01-p3", choices=("2", "3"))
    mode.add_argument("--targeted-package", type=Path)
    parser.add_argument("--expected-sha256")
    args = parser.parse_args()
    try:
        if args.targeted_package:
            require(args.expected_sha256 is not None, "A pinned target-bound package SHA-256 is required")
            print(json.dumps(attempt("3", args.targeted_package, args.expected_sha256, True), indent=2))
        else:
            print(json.dumps(attempt(args.attempt_candidate_01_p3), indent=2))
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        parser.exit(1, f"{exc}\n")

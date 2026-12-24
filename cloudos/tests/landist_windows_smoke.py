"""Boot an offline, previously accepted LTSC backup copy; never a LAN candidate install."""

import argparse
import hashlib
import json
import os
import re
import shutil
import struct
import subprocess
import time
import uuid
from pathlib import Path

from factory_gui_boot import GLOBAL_EFI, efi_boot_variables, firmware_windows
from landist_vmware import VMRUN, run_command, running_vms


SOURCE = Path("E:/CloudOS-Logo-QA-20261204/deploy-image-two-slot-01")
ROOT = Path("C:/CloudOS-Landist-QA")
EVIDENCE = Path(os.environ.get("CLOUDOS_DOCS_DIR", "E:/CloudOS-docs")) / "qa/landist-windows-smoke.json"
GIB = 1024**3
FREE_FLOOR = 22 * GIB
BOOT_ALLOWANCE = 5 * GIB
SERIAL_LIMIT = 2 * 1024**2
COPY_SECONDS = 300
DIGEST_SECONDS = 420
BOOT_SECONDS = 100
SERIAL_PATTERN = re.compile(rb"GUI-NATIVE-20261204-1820 phase=(?:manual|keep|restore) result=(?:SKIP|PASS) "
                            rb"(?:shutdown=NONE )?windows=EnterpriseS 21H2 build=19044\.[0-9]+ ui=zh-CN computer=CL-LTSC-1820"
                            rb"(?: explorerPid=[0-9]+ session=[0-9]+ marker=(?:present|absent) nativeVhd=true)?")


def require(condition, detail):
    if not condition:
        raise ValueError(detail)


def bound_gpt(source):
    header = source.read(512)
    require(header[:4] == b"KDMV" and header[72] == 0, "VMDK is not a clean VMware sparse extent")
    grains, descriptor, sectors = struct.unpack_from("<QQQ", header, 20)
    entries = struct.unpack_from("<I", header, 44)[0]
    directory = struct.unpack_from("<Q", header, 56)[0]
    require(64 <= grains <= 1024 and 1 <= descriptor <= 32 and 1 <= sectors <= 32 and 1 <= entries <= 4096,
            "Unsupported sparse header layout")
    source.seek(descriptor * 512)
    text = source.read(sectors * 512).rstrip(b"\0").decode("ascii")
    extents = [line for line in text.splitlines() if re.match(r"^(?:RW|RDONLY|NOACCESS)\s", line)]
    require('parentCID=ffffffff' in text.splitlines() and 'createType="monolithicSparse"' in text.splitlines()
            and len(extents) == 1 and re.fullmatch(r'RW \d+ SPARSE "ltsc\.vmdk"', extents[0])
            and "parentFileNameHint" not in text, "VMDK is not a single standalone local extent")
    require(0 < directory * 512 < os.fstat(source.fileno()).st_size, "Invalid grain directory")
    source.seek(directory * 512)
    table = struct.unpack("<I", source.read(4))[0]
    require(table > 0, "Missing first grain table")
    source.seek(table * 512)
    grain = struct.unpack("<I", source.read(4))[0]
    require(grain > 0, "Missing GPT grain")
    source.seek((grain + 1) * 512)
    gpt = source.read(512)
    require(gpt.startswith(b"EFI PART") and struct.unpack_from("<Q", gpt, 72)[0] == 2,
            "Missing expected GPT")
    esp = source.read(128)
    require(uuid.UUID(bytes_le=esp[:16]) == uuid.UUID("c12a7328-f81f-11d2-ba4b-00a0c93ec93b"), "First GPT entry is not an ESP")
    first, last = struct.unpack_from("<QQ", esp, 32)
    require(last > first > 0, "Invalid GPT ESP bounds")
    source.seek(0)
    return {"number": 1, "first_lba": first, "size_bytes": (last - first + 1) * 512,
            "id": str(uuid.UUID(bytes_le=esp[16:32]))}


def windows_nvram(raw, esp):
    details = firmware_windows(raw, esp)
    order = efi_boot_variables(raw)["BootOrder"]
    selected = int(details["windowsBoot"], 16).to_bytes(2, "little")
    require(not details["bootNext"] and details["bootOrder"].count(details["windowsBoot"]) == 1,
            "Backup has ambiguous EFI boot order")
    name = "BootOrder\0".encode("utf-16-le")
    record = GLOBAL_EFI + struct.pack("<III", 7, len(name) + len(order), len(name)) + name
    require(raw.count(record + order) == 1, "Cannot safely edit the copy's BootOrder")
    remaining = b"".join(part for offset in range(0, len(order), 2) if (part := order[offset:offset + 2]) != selected)
    copied = raw.replace(record + order, record + selected + remaining, 1)
    require(firmware_windows(copied, esp)["defaultTarget"] == "windows", "Copy does not default to Windows")
    return copied


def copy_disk(source, destination, expected):
    deadline = time.monotonic() + COPY_SECONDS
    digest = hashlib.sha256()
    copied = 0
    with destination.open("xb") as output:
        while block := source.read(4 * 1024**2):
            require(time.monotonic() < deadline, "Backup copy deadline exceeded")
            copied += len(block)
            require(copied <= expected, "Backup changed length during copy")
            digest.update(block)
            output.write(block)
        output.flush()
        os.fsync(output.fileno())
    print(f"Copied {copied} bytes; verifying standalone copy", flush=True)
    require(copied == expected and disk_sha256(destination, time.monotonic() + DIGEST_SECONDS) == digest.hexdigest(),
            "Backup and standalone disposable copy differ")
    return digest.hexdigest()


def disk_sha256(path, deadline):
    digest = hashlib.sha256()
    with path.open("rb") as source:
        while block := source.read(4 * 1024**2):
            require(time.monotonic() < deadline, "Disk digest deadline exceeded")
            digest.update(block)
    return digest.hexdigest()


def windows_vmx():
    return "\n".join((
        '.encoding = "UTF-8"', 'config.version = "8"', 'virtualHW.version = "21"',
        'displayName = "CloudOS LAN QA Offline LTSC Copy"', 'guestOS = "windows9-64"', 'firmware = "efi"',
        'memsize = "4096"', 'numvcpus = "2"', 'mainMem.useNamedFile = "FALSE"', 'nvram = "boot.nvram"',
        'sata0.present = "TRUE"', 'sata0.pciSlotNumber = "36"', 'sata0:0.present = "TRUE"',
        'sata0:0.deviceType = "disk"', 'sata0:0.fileName = "ltsc.vmdk"',
        'sata0:0.mode = "independent-nonpersistent"', 'ethernet0.present = "FALSE"', 'floppy0.present = "FALSE"',
        'usb.present = "FALSE"', 'sound.present = "FALSE"', 'vmci0.present = "FALSE"', 'mks.enable3d = "FALSE"',
        'serial0.present = "TRUE"', 'serial0.fileType = "file"', 'serial0.fileName = "serial.log"',
        'serial0.startConnected = "TRUE"', 'serial0.yieldOnMsrRead = "TRUE"', 'sharedFolder.maxNum = "0"',
        'isolation.tools.hgfs.disable = "TRUE"', 'isolation.tools.copy.disable = "TRUE"',
        'isolation.tools.paste.disable = "TRUE"', 'isolation.tools.dnd.disable = "TRUE"', 'uuid.action = "create"', '',
    ))


def vmrun(*args):
    return run_command([VMRUN, "-T", "ws", *args], 15)


def inventory():
    return running_vms(vmrun("list"))


def observe(folder, started):
    deadline = started + BOOT_SECONDS
    while time.monotonic() < deadline:
        require(shutil.disk_usage(folder).free >= FREE_FLOOR, "Stopped copy at the host free-space floor")
        try:
            with (folder / "serial.log").open("rb") as stream:
                data = stream.read(SERIAL_LIMIT + 1)
        except FileNotFoundError:
            data = b""
        require(len(data) <= SERIAL_LIMIT, "COM1 output exceeded bound")
        for line in data.split(b"\n")[:-1]:
            candidate = line.removesuffix(b"\r")
            if SERIAL_PATTERN.fullmatch(candidate):
                return candidate.decode("ascii")
        time.sleep(0.2)
    raise TimeoutError("No fresh stock Windows COM1 report within 100 seconds")


def smoke():
    require(os.name == "nt" and ROOT.resolve() == ROOT and SOURCE.resolve() == SOURCE, "Invalid host or redirected paths")
    baseline = inventory()
    require(not any(Path(path).is_relative_to(Path(os.path.normcase(SOURCE))) or
                    Path(path).is_relative_to(Path(os.path.normcase(ROOT))) for path in baseline), "Backup or another QA copy is running")
    require(not any(SOURCE.glob("*.lck")) and not any(SOURCE.glob("*.vmss")), "Backup has locks or suspended guest state")
    source_disk = SOURCE / "original-ltsc.vmdk"
    source_nvram = SOURCE / "measure.nvram"
    source_vmx = SOURCE / "CloudOS-Logo-Measurement.vmx"
    snapshots = {path: path.stat() for path in (source_disk, source_nvram, source_vmx)}
    vmx_data = source_vmx.read_bytes()
    nvram_data = source_nvram.read_bytes()
    require(b'cleanShutdown = "TRUE"' in vmx_data and b'softPowerOff = "TRUE"' in vmx_data, "Backup is not a clean shutdown pair")
    size = snapshots[source_disk].st_size
    require(shutil.disk_usage(ROOT.parent).free >= size + FREE_FLOOR + BOOT_ALLOWANCE, "Insufficient copy and disk growth reserve")
    ROOT.mkdir(exist_ok=True)
    folder = ROOT / "offline-windows"
    folder.mkdir()
    vmx = folder / "probe.vmx"
    ran = stopped = False
    evidence = {"class": "real-windows-offline-backup-control-not-lan-acceptance", "source": str(SOURCE), "before": sorted(baseline)}
    try:
        with source_disk.open("rb") as source:
            esp = bound_gpt(source)
            copied_nvram = windows_nvram(nvram_data, esp)
            evidence["backupDiskSha256"] = copy_disk(source, folder / "ltsc.vmdk", size)
        (folder / "boot.nvram").write_bytes(copied_nvram)
        vmx.write_text(windows_vmx(), encoding="ascii")
        print("Verified copy; starting offline VMware guest", flush=True)
        started = time.monotonic()
        try:
            ran = True
            vmrun("start", vmx, "nogui")
            evidence["serial"] = observe(folder, started)
            evidence["observedSeconds"] = round(time.monotonic() - started, 2)
        finally:
            if ran and os.path.normcase(vmx) in inventory():
                vmrun("stop", vmx, "hard")
            after = inventory()
            stopped = os.path.normcase(vmx) not in after
            evidence["after"] = sorted(after)
            require(stopped and baseline.issubset(after), "Disposable guest did not stop or protected inventory changed")
        require(all(path.stat().st_size == prior.st_size and path.stat().st_mtime_ns == prior.st_mtime_ns
                    for path, prior in snapshots.items()), "Backup metadata changed during smoke")
        print(f"Fresh COM1: {evidence['serial']}; verifying original backup remained unchanged", flush=True)
        require(disk_sha256(source_disk, time.monotonic() + DIGEST_SECONDS) == evidence["backupDiskSha256"], "Source backup bytes changed")
        require(source_nvram.read_bytes() == nvram_data and source_vmx.read_bytes() == vmx_data, "Backup NVRAM or VMX changed")
        evidence["sourceVerifiedUnchanged"] = True
        evidence["nativeVhdReported"] = "nativeVhd=true" in evidence["serial"]
    finally:
        if folder.resolve() == folder and folder.parent == ROOT and (stopped or not ran):
            shutil.rmtree(folder)
        else:
            print(f"Copy retained at {folder}; verify inventory before cleanup", flush=True)
    evidence["scratchFreeGiB"] = round(shutil.disk_usage(ROOT).free / GIB, 2)
    EVIDENCE.write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
    return evidence


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run-offline-windows-smoke", action="store_true", required=True)
    parser.parse_args()
    try:
        print(json.dumps(smoke(), indent=2))
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")

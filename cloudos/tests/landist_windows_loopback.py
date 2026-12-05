"""Isolated retained-r1 Windows console QA. Never operates on an existing VM."""

import argparse
import contextlib
import hashlib
import json
import os
import re
import secrets
import shutil
import socket
import struct
import subprocess
import time
import zlib
from pathlib import Path
from unittest.mock import patch

import landist_rc_migrate as rc
from landist_rc_vmware import FINAL_PACKAGE, PARENT, PHOTOS, QEMU, ROOT, build_iso, candidate_snapshot, guarded_parent, stop_copy
from landist_windows_r1_retry import FREE_FLOOR, RETAINED_HASH, probe_iso, tail
from landist_windows_smoke import disk_sha256, inventory, require, vmrun, windows_vmx


DISK_CAP = 5 << 30
SOURCE = rc.CHILD / "r1-retained"
BOOT_LIMIT = 390
PUBLISH_LIMIT = 1000
SERIAL_CAP = 512 << 10
PROBE_MARK = r"Users\CloudLab1820\AppData\Local\CloudOS-Landist-QA-r2.txt"
R2_NONCE = "0b3e55b930e5423bae379044"
R2_RELEASE = "28e0b053d8f3ba8779c7e51d64ed5baab1207cdeea6daa2ca7cabdf9f8a4b4f3"
R2_DISK = "988d90eb131e3ce6d6418bc4c00a7a61f9fee3e8c1f3c4f4c689b96ea6190919"
R2_NVRAM = "91a0fd6aa6e8adcab8f816ee5d93bb200924e621f5f28fab70c0578408ba7cef"
DENSE_BUNDLE = Path("E:/CloudOS-Landist-RC-20261205/RC-native-dense-03/registered")
DENSE_PACKAGE = "6ada5da14b40bbfe9a8ae299f119e5f1d1945c26b08eb2048da24a45ad928124"
DENSE_HELPER = "8f5795b29994c43516c26ed4a87193c5ff6c942e9cb61664bf6acc7f7b0ac5f5"
DENSE_RUNTIME = "1a346128c95c8c1cf97ac450c31adc1960f4ff79bd0bff1f38f8ec7eee998073"
SETTLE_BUNDLE = Path("E:/CloudOS-Landist-RC-20261205/RC-native-settle-04/registered")
SETTLE_PACKAGE = "23b6d241abd67e06afffef1958809ff2f631515a7f7128e6603616f023007ec2"
SETTLE_HELPER = "ae30d6a852d421862b269f9b1c794decbe4fc7e802973ee0ccf99d7b13e39837"
SETTLE_RUNTIME = "a52c4356fca0e51173b663917ab54c50bed063f3e88f6c141529e731b52bafdf"
BIOS_UUID = "60184d56-1224-4004-8b00-182020261204"
AUX_BYTES = 2 << 30
NVRAM_BYTES = 270840
SETTLE_AUX_ROOT = Path("E:/CloudOS-Landist-QA")
SETTLE_AUX_FLOOR = 10 << 30
SETTLE_C_OVERHEAD = 256 << 20


def package_pin(dense):
    if dense == "settle":
        return SETTLE_BUNDLE, SETTLE_PACKAGE, SETTLE_HELPER, SETTLE_RUNTIME
    if dense:
        return DENSE_BUNDLE, DENSE_PACKAGE, DENSE_HELPER, DENSE_RUNTIME
    return None, FINAL_PACKAGE, rc.FINAL_HELPER, rc.FINAL_RUNTIME


def prefix(dense):
    if dense == "settle":
        return "native-settle"
    return "native-dense" if dense else "r1-loopback"


def paths(nonce, dense=False):
    require(re.fullmatch(r"[0-9a-f]{24}", nonce), "Invalid QA nonce")
    folder = ROOT / f"{prefix(dense)}-{nonce}"
    require(ROOT.resolve() == ROOT and folder.resolve() == folder and not folder.is_junction(), "QA scratch redirected")
    return folder, folder / "rc1.vmx"


def report_path(nonce, dense=False, suffix=""):
    return PHOTOS / f"landist-{prefix(dense)}-{nonce}{suffix}.json"


def settle_aux(nonce):
    require(re.fullmatch(r"[0-9a-f]{24}", nonce), "Invalid QA nonce")
    folder = SETTLE_AUX_ROOT / f"native-settle-{nonce}"
    require(SETTLE_AUX_ROOT.is_dir() and folder.resolve() == folder and not folder.is_junction(), "QA auxiliary path redirected")
    return folder


def require_split_space(folder, auxiliary, disk_bytes=0, checkpoint_bytes=DISK_CAP + NVRAM_BYTES):
    requirements = [(folder, FREE_FLOOR + DISK_CAP - disk_bytes + SETTLE_C_OVERHEAD),
                    (auxiliary, SETTLE_AUX_FLOOR + checkpoint_bytes + AUX_BYTES)]
    shortages = []
    for path, required in requirements:
        free = shutil.disk_usage(path).free
        if free < required:
            shortages.append(f"{path.drive}: {free} B free, {required} B required")
    require(not shortages, "Insufficient split QA scratch: " + "; ".join(shortages))


@contextlib.contextmanager
def package_hashes(dense):
    if dense:
        _, _, helper, runtime = package_pin(dense)
        with patch.multiple(rc, FINAL_HELPER=helper, FINAL_RUNTIME=runtime):
            yield
    else:
        yield


def write_new(path, data):
    with path.open("xb") as file:
        file.write(data)


def save_json(path, values):
    write_new(path, (json.dumps(values, indent=2) + "\n").encode("utf-8"))


@contextlib.contextmanager
def exclusive():
    import msvcrt

    with (ROOT / "r1-loopback-exclusive.lock").open("a+b") as file:
        file.seek(0)
        msvcrt.locking(file.fileno(), msvcrt.LK_NBLCK, 1)
        try:
            yield
        finally:
            file.seek(0)
            msvcrt.locking(file.fileno(), msvcrt.LK_UNLCK, 1)


@contextlib.contextmanager
def retained_guard():
    from landist_reuse_readonly import reader

    require(SOURCE.resolve() == SOURCE and not SOURCE.is_junction() and PARENT.resolve() == PARENT,
            "Retained path redirected")
    require(not any(item.suffix.lower() in {".lck", ".vmss", ".vmem"} for path in (SOURCE, PARENT.parent)
                    for item in path.iterdir()), "Retained or cold parent locked/suspended")
    receipt = json.loads((PHOTOS / "landist-rc-r1-retained.json").read_bytes())
    source = SOURCE / "rc1-child.vmdk"
    require(Path(receipt["snapshot"]) == source and receipt["childSha256"] == RETAINED_HASH and receipt["bytes"] == 59113472
            and receipt["packageSha256"] == FINAL_PACKAGE and receipt["releaseId"] == rc.R1_RELEASE, "Wrong retained receipt")
    with guarded_parent(), contextlib.ExitStack() as stack:
        with patch.object(reader, "DISK", source):
            disk = stack.enter_context(reader.protected_image(source))
        firmware = SOURCE / "boot.nvram"
        with patch.object(reader, "DISK", firmware):
            nvram = stack.enter_context(reader.protected_image(firmware))
        require(disk_sha256(source, time.monotonic() + 20) == RETAINED_HASH, "Retained child changed")
        try:
            yield disk, nvram
        finally:
            require(disk_sha256(source, time.monotonic() + 20) == RETAINED_HASH, "Retained child changed during QA")


def dense_r2(nonce, dense=True):
    folder, _ = paths(nonce, dense)
    prior = json.loads(report_path(nonce, dense, "-publish").read_bytes())
    published = prior.get("offlinePublished") or {}
    files = prior.get("retainedFiles") or {}
    require(prior["nonce"] == nonce and Path(prior["scratch"]) == folder and prior["packageSha256"] == package_pin(dense)[1]
            and prior["outcome"] == "r2-published" and prior["protectedVMsPreserved"] and prior["retainedR1Unchanged"]
            and published["priorReleaseId"] == rc.R1_RELEASE and published["marker"] == f"CloudOS LAN final RC QA r2 {nonce}"
            and re.fullmatch(r"[0-9a-f]{64}", published["releaseId"]) and not published["draft"]
            and all(re.fullmatch(r"[0-9a-f]{64}", files.get(name, "")) for name in ("childSHA256", "nvramSHA256")),
            "Corrected r2 receipt does not bind an authenticated published predecessor")
    return published["releaseId"], files["childSHA256"], files["nvramSHA256"]


@contextlib.contextmanager
def r2_guard(nonce=R2_NONCE, dense=False):
    from landist_reuse_readonly import reader

    folder, vmx = paths(nonce, dense)
    require(not any(Path(item).parent == Path(os.path.normcase(folder)) for item in inventory())
            and not any(item.suffix.lower() in {".lck", ".vmss", ".vmem"} for item in folder.iterdir()),
            "Verified r2 is not safely offline")
    release, disk_hash, nvram_hash = dense_r2(nonce, dense) if dense else (R2_RELEASE, R2_DISK, R2_NVRAM)
    report = json.loads(report_path(nonce, dense, "-publish" if dense else "-publish-continued").read_bytes())
    require(report["outcome"] == "r2-published" and report["offlinePublished"]["releaseId"] == release and
            f"LANDIST_PUBLISH_EXIT:{nonce}:0" in report["publishTail"] and "reboot: Power down" in report["publishTail"],
            "No verified r2 publication and clean power-down")
    with retained_guard(), contextlib.ExitStack() as stack:
        disk_path = folder / "rc1-child.vmdk"
        firmware = folder / "boot.nvram"
        with patch.object(reader, "DISK", disk_path):
            disk = stack.enter_context(reader.protected_image(disk_path))
        with patch.object(reader, "DISK", firmware):
            nvram = stack.enter_context(reader.protected_image(firmware))
        require(disk_sha256(disk_path, time.monotonic() + 90) == disk_hash and disk_sha256(firmware, time.monotonic() + 5) == nvram_hash,
                "Preserved r2 VMDK or NVRAM changed")
        try:
            yield disk, nvram
        finally:
            require(disk_sha256(disk_path, time.monotonic() + 90) == disk_hash and disk_sha256(firmware, time.monotonic() + 5) == nvram_hash,
                    "Preserved r2 changed during QA")


def windows_receipt(text, nonce, revision=2, prior_nonce=R2_NONCE):
    if revision == 2:
        return rc.windows_receipt(text, nonce)
    require(re.fullmatch(r"[0-9a-f]{24}", prior_nonce) and prior_nonce != nonce, "Invalid predecessor nonce")
    pattern = rf"^LANDIST_WINDOWS:{nonce}:r3:nativeVhd=True:marker=True:explorer=[1-9]\d*:inherited={prior_nonce}\r?$"
    matches = list(re.finditer(pattern, text, re.M))
    if len(matches) == 1 and f"LANDIST_FINAL_UPDATE_EXIT:{nonce}:0" in text[:matches[0].start()]:
        return matches[0][0].rstrip("\r")
    return None


def r3_probe(folder, nonce, prior_nonce=R2_NONCE):
    source = Path(__file__).with_name("landist_windows_probe.cs")
    text = source.read_text(encoding="ascii")
    old, new = 'private const string Revision = "r2";', 'private const string Revision = "r3";'
    anchor = "            EnableLocalShutdown();"
    require(text.count(old) == text.count(anchor) == 1, "Unexpected r3 probe template")
    inherited = ('            Require(File.ReadAllText(Path.Combine(directory, "CloudOS-Landist-QA-r2.txt"), Encoding.ASCII) == '
                 f'"CloudOS LAN final RC QA r2 {prior_nonce}\\r\\n", "inherited r2 marker bytes");\n')
    text = text.replace(old, new).replace(anchor, inherited + anchor)
    require(text.count(' + shellPid + "\\r\\n"') == 1, "Unexpected r3 receipt template")
    text = text.replace(' + shellPid + "\\r\\n"', f' + shellPid + ":inherited={prior_nonce}\\r\\n"')
    prototype = folder / "r3-probe-template.cs"
    write_new(prototype, text.encode("ascii"))
    original = Path.read_text

    def read(path, *args, **kwargs):
        return text if path == source else original(path, *args, **kwargs)

    with patch.object(Path, "read_text", read):
        return probe_iso(folder, nonce, native_probe=True)


def backing_chain(disk):
    probe = subprocess.run([QEMU, "info", "--output=json", "--backing-chain", disk], check=True, capture_output=True, timeout=20)
    chain = json.loads(probe.stdout)
    require([Path(layer["filename"]) for layer in chain] == [disk, PARENT] and
            all(item["format"] == "vmdk" and item["virtual-size"] == 128 << 30 for item in chain), "Wrong backing chain")


def guard_budget(folder, auxiliary=None):
    require((folder / "rc1-child.vmdk").stat().st_size <= DISK_CAP and shutil.disk_usage(folder).free >= FREE_FLOOR,
            "Child or host free-space budget exceeded")
    if auxiliary is not None:
        require(shutil.disk_usage(auxiliary).free >= SETTLE_AUX_FLOOR, "Auxiliary QA volume fell below its floor")
        files = [item for item in folder.iterdir() if item.is_file() and item.name != "rc1-child.vmdk"]
        require(not any(item.suffix.lower() in {".vmem", ".vmss", ".vmsn"} for item in files),
                "Unexpected VMware memory/suspend file on the working volume")
        require(sum(item.stat().st_size for item in files if item.exists()) <= SETTLE_C_OVERHEAD, "Working-volume auxiliary cap exceeded")


def require_publish_space(folder, disk_bytes, checkpoint_bytes=0):
    required = FREE_FLOOR + DISK_CAP - disk_bytes + AUX_BYTES + checkpoint_bytes
    free = shutil.disk_usage(folder).free
    require(free >= required, f"Insufficient bounded QA scratch for publish/checkpoint: {free} B free, {required} B required")


def guest_poweroff(log, vmx_pid):
    guest = "Chipset: The guest has requested that the virtual machine be powered off."
    clean = 'ConfigDB: Setting cleanShutdown = "TRUE"'
    finished = "VMX exit (0)."
    start = re.findall(r"Log for VMware Workstation pid=(\d+) version=", log)
    return (start == [str(vmx_pid)] and log.count(guest) == 1 and log.count(clean) == 1 and log.count(finished) == 1
            and log.index(guest) < log.index(clean) < log.index(finished)
            and "VMAutomationPowerOff:" not in log[:log.index(guest)])


def config(nonce):
    settings = windows_vmx().replace('"ltsc.vmdk"', '"rc1-child.vmdk"').replace('"independent-nonpersistent"', '"independent-persistent"')
    return settings.replace('memsize = "4096"', 'memsize = "2048"').replace(
        'uuid.action = "create"', 'uuid.bios = "56 4d 18 60 24 12 04 40-8b 00 18 20 20 26 12 04"\nuuid.action = "keep"').replace(
        'displayName = "CloudOS LAN QA Offline LTSC Copy"', f'displayName = "CloudOS QA loopback {nonce}"')


def optical(image):
    require(re.fullmatch(r"(?:[a-z./-]+|E:/CloudOS-Landist-QA/native-settle-[0-9a-f]{24}/(?:dense-install|probe|(?:publish|update)-setup/stage)\.iso)", image),
            "Bad optical path")
    return ('ide0:0.present = "TRUE"\nide0:0.deviceType = "cdrom-image"\n'
            f'ide0:0.fileName = "{image}"\nide0:0.startConnected = "TRUE"\n')


def stage(vmx, nonce, name, task=None, setup_nonce=None, auxiliary=None):
    folder = vmx.parent
    setup_nonce = setup_nonce or nonce
    media_folder = f"{name}-setup"
    replacement = patch.object(rc, "update_script", task) if task else contextlib.nullcontext()
    with replacement:
        media = rc.make_media((auxiliary or folder) / media_folder, setup_nonce, final=True, update=True, settle=True)
    serial = f"{name}-setup.log"
    settings = config(nonce).replace('firmware = "efi"', 'firmware = "bios"').replace('memsize = "2048"', 'memsize = "1024"')
    vmx.write_text(settings.replace('"serial.log"', f'"{serial}"') + optical(media.as_posix() if auxiliary else f"{media_folder}/stage.iso") +
                   'bios.bootOrder = "cdrom"\n', encoding="ascii")
    text = rc.await_marker(vmx, serial, f"LANDIST_MIGRATION_SETUP:{setup_nonce}:", 85, graceful=True,
                           child_cap=DISK_CAP, free_floor=FREE_FLOOR, budget_check=lambda: guard_budget(folder, auxiliary))
    require(f"LANDIST_MIGRATION_SETUP:{setup_nonce}:0" in text, "Isolated P3 staging did not succeed")


def listeners(port):
    output = subprocess.check_output(["netstat.exe", "-ano", "-p", "TCP"], text=True, errors="replace", timeout=6)
    entries = []
    for line in output.splitlines():
        row = line.split()
        if len(row) == 5 and row[0] == "TCP" and row[1].endswith(f":{port}") and row[2] in {"0.0.0.0:0", "[::]:0"}:
            require(row[4].isdecimal(), "Cannot identify listener PID")
            entries.append((row[1], int(row[4])))
    return entries


def verify_listener(vmx, port, pid=None):
    entries = listeners(port)
    require(len(entries) == 1 and entries[0][0] == f"127.0.0.1:{port}", "Console does not have exactly one IPv4 loopback listener")
    owner = entries[0][1]
    require(pid is None or owner == pid, "Console listener owner changed")
    command = f"Get-CimInstance Win32_Process -Filter 'ProcessId={owner}' | Select-Object Name,CommandLine | ConvertTo-Json -Compress"
    process = json.loads(subprocess.check_output(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command],
                                                 timeout=10))
    require(process["Name"].lower() == "vmware-vmx.exe" and
            process["CommandLine"].strip().lower().endswith(f'"{vmx}"'.lower()) and os.path.normcase(vmx) in inventory(),
            "Listener does not belong to this running QA VMX")
    return owner


def named_protected():
    command = "Get-CimInstance Win32_Process -Filter \"Name='vmware-vmx.exe'\" | Select-Object ProcessId,CommandLine | ConvertTo-Json -Compress"
    rows = json.loads(subprocess.check_output(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command], timeout=12))
    rows = rows if isinstance(rows, list) else [rows]
    found = {}
    for row in rows:
        path = re.search(r'"([^"\r\n]+\.vmx)"\s*$', row["CommandLine"], re.I)
        if path and os.path.normcase(path[1]) in rc.PROTECTED_VMXS:
            found[os.path.normcase(path[1])] = row["ProcessId"]
    require(set(found) == rc.PROTECTED_VMXS and rc.PROTECTED_VMXS <= inventory(), "Named protected VM inventory differs")
    return found


def console_args(vmx):
    settings = vmx.read_text(encoding="utf-8")
    for expected in ('RemoteDisplay.vnc.ip = "127.0.0.1"', 'sata0:0.fileName = "rc1-child.vmdk"', 'ethernet0.present = "FALSE"'):
        require(settings.splitlines().count(expected) == 1, "VMX console or disk binding differs")
    port = re.findall(r'^RemoteDisplay\.vnc\.port = "(\d{4,5})"\s*$', settings, re.M | re.I)
    password = re.findall(r'^RemoteDisplay\.vnc\.password = "([a-z0-9]{8})"\s*$', settings, re.M | re.I)
    require(len(port) == len(password) == 1, "QA console credentials not pinned")
    return int(port[0]), password[0]


@contextlib.contextmanager
def console(vmx):
    from cryptography.hazmat.decrepit.ciphers.algorithms import TripleDES
    from cryptography.hazmat.primitives.ciphers import Cipher, modes

    port, password = console_args(vmx)
    owner = verify_listener(vmx, port)
    with socket.create_connection(("127.0.0.1", port), timeout=5) as connection, connection.makefile("rb") as stream:
        deadline = time.monotonic() + 25

        def receive(size):
            require(time.monotonic() < deadline, "RFB deadline")
            data = stream.read(size)
            require(len(data) == size, "RFB short read")
            return data

        require(receive(12) == b"RFB 003.008\n", "Unexpected RFB version")
        connection.sendall(b"RFB 003.008\n")
        require(2 in receive(receive(1)[0]), "Console did not offer authentication")
        connection.sendall(b"\x02")
        key = bytes(int(f"{byte:08b}"[::-1], 2) for byte in password.encode("ascii"))
        cipher = Cipher(TripleDES(key * 3), modes.ECB()).encryptor()
        connection.sendall(cipher.update(receive(16)) + cipher.finalize())
        require(receive(4) == bytes(4), "Console authentication failed")
        connection.sendall(b"\x01")
        width, height, _, size = struct.unpack(">HH16sI", receive(24))
        require(320 <= width <= 4096 and 240 <= height <= 2160 and size <= 65536, "Unexpected RFB framebuffer")
        receive(size)
        verify_listener(vmx, port, owner)
        yield connection, receive, width, height, owner


def png_chunk(name, data):
    return struct.pack(">I", len(data)) + name + data + struct.pack(">I", zlib.crc32(name + data))


def shot(vmx, label):
    require(re.fullmatch(r"[a-z0-9-]{1,24}", label), "Invalid screenshot label")
    with console(vmx) as (connection, receive, width, height, _):
        connection.sendall(struct.pack(">BxxxBBBBHHHBBBxxx", 0, 32, 24, 0, 1, 255, 255, 255, 16, 8, 0))
        connection.sendall(struct.pack(">BBHi", 2, 0, 1, 0))
        connection.sendall(struct.pack(">BBHHHH", 3, 0, 0, 0, width, height))
        pixels = bytearray(width * height * 3)
        while True:
            kind = receive(1)[0]
            if kind == 0:
                _, count = struct.unpack(">BH", receive(3))
                require(0 < count <= 256, "RFB rectangle limit")
                remaining = width * height
                for _ in range(count):
                    left, top, columns, rows, encoding = struct.unpack(">HHHHi", receive(12))
                    remaining -= columns * rows
                    require(remaining >= 0 and encoding == 0 and left + columns <= width and top + rows <= height, "Invalid RFB rectangle")
                    data = receive(columns * rows * 4)
                    for row in range(rows):
                        offset = ((top + row) * width + left) * 3
                        line = data[row * columns * 4 : (row + 1) * columns * 4]
                        stop = offset + columns * 3
                        pixels[offset:stop:3], pixels[offset+1:stop:3], pixels[offset+2:stop:3] = line[2::4], line[1::4], line[::4]
                break
            if kind == 2:
                continue
            require(kind == 3, "Unexpected RFB server message")
            size = struct.unpack(">xxxI", receive(7))[0]
            require(size <= 65536, "RFB clipboard length exceeds bound")
            receive(size)
    scanlines = b"".join(b"\x00" + pixels[row*width*3:(row+1)*width*3] for row in range(height))
    png = b"\x89PNG\r\n\x1a\n" + png_chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
    png += png_chunk(b"IDAT", zlib.compress(scanlines)) + png_chunk(b"IEND", b"")
    path = vmx.parent / f"{label}.png"
    write_new(path, png)
    return path


def keyboard(vmx, action):
    with console(vmx) as (connection, _, _, _, _):
        def event(down, code):
            connection.sendall(struct.pack(">BBxxI", 4, down, code))

        def tap(code):
            event(True, code)
            event(False, code)

        if action == "open-run":
            event(True, 0xffeb)
            tap(ord("r"))
            event(False, 0xffeb)
        elif action == "escape":
            tap(0xff1b)
        elif action == "enter":
            tap(0xff0d)
        else:
            commands = {"list-media": "cmd /k vol e:", "enter-probe-path": r"E:\LandistProbe.exe",
                        "shutdown-command": "shutdown /s /t 0", "guest-computer": "hostname"}
            require(action in commands, "Not a QA input action")
            text = commands[action]
            for char in text:
                shift = char.isupper() or char == ":"
                if shift:
                    event(True, 0xffe1)
                tap(ord(";" if char == ":" else char.lower()))
                if shift:
                    event(False, 0xffe1)
                time.sleep(0.02)


def install_dense(vmx, nonce, snapshot, report, auxiliary=None):
    archive, manifest, inputs = snapshot
    folder = vmx.parent
    package = report["packageSha256"]
    media = (auxiliary or folder) / "dense-install.iso"
    build_iso(media.parent, archive, manifest, inputs, nonce, BIOS_UUID, package, media.name)
    serial = "dense-install.log"
    settings = config(nonce).replace('firmware = "efi"', 'firmware = "bios"').replace('memsize = "2048"', 'memsize = "1024"')
    vmx.write_text(settings.replace('"serial.log"', f'"{serial}"') + optical(media.as_posix() if auxiliary else media.name) +
                   'bios.bootOrder = "cdrom"\n', encoding="ascii")
    rc.await_marker(vmx, serial, f"LANDIST_RC_INSTALL_EXIT:{nonce}:", 110, graceful=True,
                    child_cap=DISK_CAP, free_floor=FREE_FLOOR, budget_check=lambda: guard_budget(folder, auxiliary))
    lines = tail(folder / serial, SERIAL_CAP).splitlines()
    verified = f"LANDIST_RC_P3_VERIFIED:{nonce}:{package}"
    done = f"LANDIST_RC_INSTALL_EXIT:{nonce}:0"
    require(lines.count(verified) == lines.count(done) == 1 and lines.index(verified) < lines.index(done)
            and any("reboot: Power down" in line for line in lines[lines.index(done)+1:]), "No clean, verified P3-only install")
    report["p3InstallVerified"] = True


def boot(nonce, revision=2, dense=False, prior_nonce=R2_NONCE):
    folder, vmx = paths(nonce, dense)
    auxiliary = settle_aux(nonce) if dense == "settle" else None
    bundle, package, helper, runtime = package_pin(dense)
    snapshot = None
    if dense:
        snapshot = candidate_snapshot(bundle, package, target_bound=True)
        require(snapshot[1]["inputs"]["usr/local/libexec/cloudos-factory-native"] == helper
                and snapshot[1]["inputs"]["usr/local/libexec/cloudos-runtime"] == runtime, "Wrong corrected binaries")
    predecessor, source_digest = ((dense_r2(prior_nonce, dense)[:2] if dense else (R2_RELEASE, R2_DISK)) if revision == 3
                                  else (rc.R1_RELEASE, RETAINED_HASH))
    report = {"nonce": nonce, "scratch": str(folder), "packageSha256": package,
              "retainedR1Sha256": RETAINED_HASH,
              "outcome": "not-started", "windowsMarker": None, "poweredOffBeforeCleanup": False}
    report["targetRevision"] = revision
    report["inputChildSHA256"] = source_digest
    report["priorReleaseId"] = predecessor
    if revision == 3:
        report["priorNonce"] = prior_nonce
    with exclusive(), package_hashes(dense), (r2_guard(prior_nonce, dense) if revision == 3 else retained_guard()) as (source, nvram):
        baseline = inventory()
        report["protectedPIDsBefore"] = named_protected()
        require(not any(Path(item).is_relative_to(Path(os.path.normcase(ROOT))) for item in baseline), "Another C: QA VM is running")
        require(not folder.exists() and not report_path(nonce, dense).exists() and
                sum(candidate.is_dir() for candidate in ROOT.glob(f"{prefix(dense)}-*")) < (3 if revision == 3 or dense else 2),
                "Fresh scratch and bounded replay attempts required")
        if auxiliary:
            require(not auxiliary.exists(), "QA auxiliary folder already exists")
            require_split_space(ROOT, SETTLE_AUX_ROOT)
            auxiliary.mkdir()
            report["auxiliaryScratch"] = str(auxiliary)
        else:
            require_publish_space(ROOT, 0)
        report["freeBytesBefore"] = shutil.disk_usage(ROOT).free
        folder.mkdir()
        disk = folder / "rc1-child.vmdk"
        try:
            with disk.open("xb") as target:
                shutil.copyfileobj(source, target, 1 << 20)
            require(disk_sha256(disk, time.monotonic() + 90) == source_digest, "Fresh child differs from retained revision")
            backing_chain(disk)
            media_folder = auxiliary or folder
            report["probeMediaSha256"] = r3_probe(media_folder, nonce, prior_nonce) if revision == 3 else probe_iso(media_folder, nonce, native_probe=True)
            if dense and revision == 2:
                install_dense(vmx, nonce, snapshot, report, auxiliary)
            update = None
            if revision == 3:
                original = rc.update_script

                def update(setup, unit, *_arguments):
                    return original(setup, unit, 2, predecessor, settle=True)

            stage(vmx, nonce, "update", update, auxiliary=auxiliary)
            firmware = nvram.read(512 << 10)
            require(len(firmware) == NVRAM_BYTES, "Wrong retained NVRAM size")
            (folder / "boot.nvram").write_bytes(firmware)
            with socket.socket() as reservation:
                reservation.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
                reservation.bind(("127.0.0.1", 0))
                port = reservation.getsockname()[1]
                password = "".join(secrets.choice("abcdefghijklmnopqrstuvwxyz0123456789") for _ in range(8))
                vmx.write_text(config(nonce).replace('"serial.log"', '"windows.log"') + optical((auxiliary / "probe.iso").as_posix() if auxiliary else "probe.iso") +
                               'RemoteDisplay.vnc.enabled = "TRUE"\nRemoteDisplay.vnc.ip = "127.0.0.1"\n' +
                               f'RemoteDisplay.vnc.port = "{port}"\nRemoteDisplay.vnc.password = "{password}"\n', encoding="ascii")
            require(not listeners(port), "Console port was taken after reservation")
            vmrun("start", vmx, "nogui")
            listen_deadline = time.monotonic() + 12
            while not listeners(port) and time.monotonic() < listen_deadline:
                time.sleep(0.25)
            with console(vmx) as (_, _, width, height, owner):
                report["loopback"] = {"address": "127.0.0.1", "port": port, "vmxPID": owner, "initialFrame": [width, height]}
            print(f"Authenticated exact VMX: {nonce} 127.0.0.1:{port} pid={owner}", flush=True)
            deadline = time.monotonic() + BOOT_LIMIT
            while time.monotonic() < deadline:
                guard_budget(folder, auxiliary)
                text = tail(folder / "windows.log", SERIAL_CAP)
                if os.path.normcase(vmx) not in inventory():
                    report["windowsMarker"] = windows_receipt(tail(folder / "windows.log", SERIAL_CAP), nonce, revision, prior_nonce)
                    vmx_log = tail(folder / "vmware.log", 2 << 20)
                    report["poweredOffBeforeCleanup"] = guest_poweroff(vmx_log, owner) if dense else "VMAutomationPowerOff:" not in vmx_log
                    report["outcome"] = "probe-shutdown" if report["windowsMarker"] else "poweroff-without-probe"
                    break
                if re.search(rf"^LANDIST_FINAL_UPDATE_EXIT:{nonce}:[1-9][0-9]*\r?$", text, re.M):
                    report["outcome"] = "update-rejected"
                    break
                time.sleep(1)
            else:
                report["outcome"] = "bounded-timeout"
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            report["error"] = str(error)
        finally:
            if vmx.exists():
                stop_copy(vmx)
                if 'RemoteDisplay.vnc' in vmx.read_text(encoding="utf-8"):
                    vmx.write_text(config(nonce), encoding="ascii")
            report["protectedPIDsAfter"] = named_protected()
            report["protectedVMsPreserved"] = report["protectedPIDsAfter"] == report["protectedPIDsBefore"]
            report["retainedR1Unchanged"] = disk_sha256(SOURCE / "rc1-child.vmdk", time.monotonic() + 20) == RETAINED_HASH
            report["windowsTail"] = tail(folder / "windows.log", SERIAL_CAP)[-14000:]
            report["childBytes"] = disk.stat().st_size if disk.exists() else 0
            report["freeBytesAfter"] = shutil.disk_usage(ROOT).free
            save_json(report_path(nonce, dense), report)
    print(json.dumps(report), flush=True)
    return bool(report["windowsMarker"] and report["poweredOffBeforeCleanup"] and report["protectedVMsPreserved"] and report["retainedR1Unchanged"])


def dense_allocation(record, cluster_size, name):
    file_flags = record.attributes.STANDARD_INFORMATION.file_attributes
    data = [attr.header for attr in record.attributes.DATA if attr.header.name == ""]
    require(data and all(not header.resident for header in data), f"Missing nonresident unnamed $DATA in {name}")
    data_flags = 0
    for header in data:
        data_flags |= header.flags
    runs = record.dataruns()
    logical = record.size()
    require(runs and all(length > 0 for _, length in runs) and sum(length for _, length in runs) * cluster_size >= logical,
            f"Invalid NTFS runlist for {name}")
    holes = sum(length for lcn, length in runs if lcn is None) * cluster_size
    require(not (file_flags & 0x4A00 or data_flags or holes),
            f"Not a dense VHDX: {name} fileFlags=0x{file_flags:04x} dataFlags=0x{data_flags:04x} holes={holes}")
    return {"fileFlagsHex": f"0x{file_flags:04x}", "unnamedDataFlagsHex": f"0x{data_flags:04x}",
            "logicalBytes": logical, "runlistHolesBytes": holes}


def verify_content(disk_path, nonce, version, staged_publish=None, revision=2, *, dense=False,
                   prior_nonce=R2_NONCE, prior_release=R2_RELEASE):
    from landist_reuse_readonly import ExtFS, RangeStream, points, read_catalog, read_state, reader, vmdk
    from dissect.hypervisor.disk import vhdx
    import uuid

    backing_chain(disk_path)
    with contextlib.ExitStack() as stack:
        ancestor = stack.enter_context(PARENT.open("rb"))
        with patch.object(reader, "DISK", disk_path):
            child = stack.enter_context(reader.protected_image(disk_path))
        parent_disk = vmdk.VMDK(reader.ReadView(ancestor, str(PARENT)))

        def only_cold_parent(_name, hint):
            require(Path(hint) == PARENT, "Wrong VMDK parent hint")
            return parent_disk

        with patch.object(vmdk, "open_parent", only_cold_parent):
            disk = vmdk.VMDK(reader.ReadView(child, str(disk_path)))
        parts = reader.gpt(disk, disk.size, 512, mirror=True)["partitions"]
        require([part["number"] for part in parts] == [1, 2, 3, 4], "Wrong native lab partition map")
        system = ExtFS(RangeStream(disk, parts[2]["offset_bytes"], parts[2]["size_bytes"]))
        catalog = read_catalog(system)
        require(catalog is not None, "Cannot authenticate local catalog")
        if staged_publish:
            name = f"landist-final-{staged_publish}.service"
            require(read_state(system, f"/usr/local/libexec/{name}.sh", 8192) == publish_task(nonce)(staged_publish, name),
                    "Staged publish task bytes differ")
            link = system.get(f"/etc/systemd/system/multi-user.target.wants/{name}")
            require(link.link == f"../{name}", "Staged publish unit is not enabled")
        draft = catalog.get("draft")
        require(bool(draft) == (version == revision - 1), "Draft state differs")
        history = catalog["release"]["records"]
        predecessor = rc.R1_RELEASE if revision == 2 else prior_release
        require(len(history) == version and history[0]["id"] == rc.R1_RELEASE and history[-1]["revision"] == version and
                (history[revision - 2]["id"] == predecessor) and
                (version != revision or history[-1]["parentID"] == predecessor), "Wrong authenticated release ancestry")
        cache = reader.partition_ntfs(disk, parts[3])

        def flags(volume, label):
            value = struct.unpack_from("<H", volume.mft.get(3).attributes.VOLUME_INFORMATION.data(), 10)[0]
            require(volume.volume_name == label and value in (0, 0x80) and reader.guest_record(volume, "hiberfil.sys") is None,
                    f"{label} dirty, unexpected flags or hibernation file")
            return value

        outside = flags(cache, "WINCACHE")
        published = catalog["published"]
        loaded = {}

        def load(name, parent=None, parent_name=None):
            record = points.require_record(cache, f"CloudOS\\Boot\\{name}")
            handle = stack.enter_context(record.open())
            points.vhdx_metadata(handle, record.size())
            handle.seek(0)

            def only_sibling(_name, locator):
                relative = locator.get("relative_path", "").removeprefix(".\\")
                require(parent is not None and relative.casefold() == parent_name and
                        uuid.UUID(locator["parent_linkage"]) == uuid.UUID(bytes_le=parent.header.data_write_guid),
                        "Wrong VHDX locator or parent linkage")
                return parent

            with patch.object(vhdx, "open_parent", only_sibling):
                node = vhdx.VHDX(reader.ReadView(handle, name))
            require(node.has_parent == bool(parent) and node.size == 36 << 30, "Wrong QA VHDX geometry")
            loaded[name] = (node, record)
            return node

        base = load("base.vhdx")
        head_name = f"version-{published}.vhdx"
        head = load(head_name, base, "base.vhdx")
        selected = load("active.vhdx", head, head_name) if draft else head

        def windows(node):
            volumes = reader.gpt(node, node.size, node.sector_size, mirror=True)["partitions"]
            return reader.partition_ntfs(node, next(item for item in volumes if item["number"] == 2 and item["type"] == reader.BASIC))

        inner = windows(selected)
        inside = flags(inner, "Windows")
        marker = PROBE_MARK.replace("r2.txt", f"r{revision}.txt")
        expected = f"CloudOS LAN final RC QA r{revision} {nonce}\r\n".encode("ascii")
        record = points.require_record(inner, marker)
        require(reader.guest_bytes(record, 1024) == expected, "Offline Windows marker bytes differ")
        require(reader.guest_record(windows(base), marker) is None, "Sealed V0 unexpectedly contains marker")
        if draft:
            require(reader.guest_record(windows(head), marker) is None, "Predecessor unexpectedly contains new marker")
        result = {"outerNTFSFlags": outside, "innerNTFSFlags": inside, "marker": expected.decode("ascii").strip(),
                  "publishedGeneration": published, "releaseId": history[-1]["id"], "priorReleaseId": predecessor,
                  "baseSha256": history[-1]["v0Digest"], "r1Ancestor": history[0]["id"],
                  "draft": bool(draft), "readOnlyNoReplay": True}
        if revision == 3:
            inherited = f"CloudOS LAN final RC QA r2 {prior_nonce}\r\n".encode("ascii")
            require(reader.guest_bytes(points.require_record(inner, PROBE_MARK), 1024) == inherited,
                    "The inherited r2 marker differs")
            result["inheritedMarker"] = inherited.decode("ascii").strip()
        if not draft:
            result["publishedBytes"] = loaded[head_name][1].size()
            result["publishedSHA256"] = points.hash_record(loaded[head_name][1])["sha256"]
            require(result["publishedSHA256"] == history[-1]["v1Digest"], "Published bytes differ from authenticated V1 digest")
        if dense:
            check = ["active.vhdx"] if draft else [head_name, f"blank-{published}.vhdx"]
            if draft and revision == 3:
                check.append(head_name)
            result["p4DenseFiles"] = {name: dense_allocation(points.require_record(cache, f"CloudOS\\Boot\\{name}"),
                                                               cache.cluster_size, name) for name in check}
        return result


def publish_task(nonce, revision=2, prior_release=R2_RELEASE):
    prior = rc.R1_RELEASE if revision == 2 else prior_release
    def build(_setup_nonce, unit, *_args):
        return f'''#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
finish() {{ status=$?; sync; echo LANDIST_PUBLISH_EXIT:{nonce}:$status; systemctl --no-block poweroff; }}
trap finish EXIT
echo LANDIST_PUBLISH_START:{nonce}
test "$(findmnt -n -o UUID /)" = '{rc.TARGET_UUID}'
test -d /sys/firmware/efi/efivars
test "$(tr A-Z a-z </sys/class/dmi/id/product_uuid)" = 60184d56-1224-4004-8b00-182020261204
test "$(ls /sys/class/net)" = lo
echo '{rc.FINAL_HELPER}  /usr/local/libexec/cloudos-factory-native' | sha256sum -c -
echo '{rc.FINAL_RUNTIME}  /usr/local/libexec/cloudos-runtime' | sha256sum -c -
rm /etc/systemd/system/multi-user.target.wants/{unit}
sync
helper=/usr/local/libexec/cloudos-factory-native
before=$("$helper" baseline-status)
printf '%s\n' "$before"
printf '%s\n' "$before" | grep -Fq '"draft":true'
printf '%s\n' "$before" | grep -Fq '"publishedRevision":{revision - 1},"publishedReleaseId":"{prior}"'
sleep 12
udevadm settle --timeout=15
/usr/local/sbin/cloudos-image-authorize win10-ltsc publish
/usr/local/libexec/cloudos-runtime desktop-image --system-id win10-ltsc --operation publish
after=$("$helper" baseline-status)
printf '%s\n' "$after"
printf '%s\n' "$after" | grep -Fq '"draft":false'
printf '%s\n' "$after" | grep -Fq '"publishedRevision":{revision}'
printf '%s\n' "$after" | grep -Fq '"verification":"authenticated-catalog"'
'''.encode("ascii")
    return build


def copy_checkpoint_file(source, destination, size):
    digest = hashlib.sha256()
    with destination.open("xb") as target:
        remaining = size
        while remaining:
            block = source.read(min(remaining, 1 << 20))
            require(block, f"Truncated checkpoint input: {destination.name}")
            target.write(block)
            digest.update(block)
            remaining -= len(block)
        require(not source.read(1), f"Checkpoint input grew: {destination.name}")
        target.flush()
        os.fsync(target.fileno())
    value = digest.hexdigest()
    require(disk_sha256(destination, time.monotonic() + 90) == value, f"Checkpoint copy differs: {destination.name}")
    return value


@contextlib.contextmanager
def hold_draft_checkpoint(folder, nonce, revision, offline, auxiliary):
    from landist_reuse_readonly import reader

    require(offline["draft"] and offline["readOnlyNoReplay"], "Checkpoint requires a verified offline draft")
    checkpoint = auxiliary / "prepublish-clean"
    require(not checkpoint.exists() and checkpoint.resolve() == checkpoint, "Checkpoint must be new and unredirected")
    names = ("rc1-child.vmdk", "boot.nvram")
    source_size = (folder / names[0]).stat().st_size
    require(0 < source_size <= DISK_CAP and (folder / names[1]).stat().st_size == NVRAM_BYTES, "Unexpected checkpoint inputs")
    require_split_space(folder, auxiliary, source_size, source_size + NVRAM_BYTES)
    checkpoint.mkdir()
    receipt = {"nonce": nonce, "targetRevision": revision, "packageSha256": SETTLE_PACKAGE, "scratch": str(checkpoint),
               "offlineDraft": offline, "diskBytes": source_size, "nvramBytes": NVRAM_BYTES, "hashes": {},
               "bootReceiptSHA256": hashlib.sha256(report_path(nonce, "settle").read_bytes()).hexdigest()}
    with contextlib.ExitStack() as stack:
        for name, size in zip(names, (source_size, NVRAM_BYTES)):
            path = folder / name
            with patch.object(reader, "DISK", path), reader.protected_image(path) as source:
                receipt["hashes"][name] = copy_checkpoint_file(source, checkpoint / name, size)
            with patch.object(reader, "DISK", checkpoint / name):
                stack.enter_context(reader.protected_image(checkpoint / name))
        backing_chain(checkpoint / names[0])
        require_split_space(folder, auxiliary, source_size, 0)
        save_json(checkpoint / "receipt.json", receipt)
        print(f"Preserved byte-verified prepublish draft: {checkpoint}", flush=True)
        try:
            yield receipt
        finally:
            for name, digest in receipt["hashes"].items():
                require(disk_sha256(checkpoint / name, time.monotonic() + 90) == digest, f"Retained draft changed: {name}")


def publish(nonce, prepared_nonce=None, revision=2, dense=False, recheck_shutdown=False):
    from landist_native_publish_evidence import commit_record

    folder, vmx = paths(nonce, dense)
    auxiliary = settle_aux(nonce) if dense == "settle" else None
    disk = folder / "rc1-child.vmdk"
    package = package_pin(dense)[1]
    report = json.loads(report_path(nonce, dense).read_bytes())
    if auxiliary:
        require(auxiliary.is_dir() and Path(report["auxiliaryScratch"]) == auxiliary, "Auxiliary boot evidence differs")
    prior_nonce = report.get("priorNonce", R2_NONCE)
    prior_release = dense_r2(prior_nonce, dense)[0] if dense and revision == 3 else R2_RELEASE
    if dense:
        require(prepared_nonce is None and report["nonce"] == nonce and report["targetRevision"] == revision
                and report["packageSha256"] == package
                and (report.get("p3InstallVerified") is True if revision == 2 else report["priorReleaseId"] == prior_release),
                "No pinned corrected-package boot receipt")
    require(not recheck_shutdown or (dense and not report["poweredOffBeforeCleanup"]), "No dense shutdown false negative to recheck")
    require(report["scratch"] == str(folder) and report["outcome"] == "probe-shutdown" and
            (report["poweredOffBeforeCleanup"] or recheck_shutdown) and
            report["retainedR1Unchanged"] and report["protectedVMsPreserved"] and
            windows_receipt(tail(folder / "windows.log", SERIAL_CAP), nonce, revision, prior_nonce) == report["windowsMarker"] and report["windowsMarker"],
            "No bound clean shutdown receipt")
    serial = "publish.log"
    require(not (folder / serial).exists(), "One publish attempt only")
    if prepared_nonce:
        require(re.fullmatch(r"[0-9a-f]{24}", prepared_nonce) and prepared_nonce != nonce, "Invalid publish staging nonce")
        previous = json.loads((PHOTOS / f"landist-r1-loopback-{nonce}-publish.json").read_bytes())
        require(not (PHOTOS / f"landist-r1-loopback-{nonce}-publish-continued.json").exists(), "Prepared publish was already attempted")
        require(previous["outcome"] == "not-committed" and previous["error"] == "Isolated P3 staging did not succeed" and
                f"LANDIST_MIGRATION_SETUP:{prepared_nonce}:0" in tail(folder / "publish-setup.log", SERIAL_CAP).splitlines(),
                "Cannot confirm the exact successful setup with no publish")
    else:
        require(not ((auxiliary or folder) / "publish-setup").exists() and not report_path(nonce, dense, "-publish").exists(),
                "Publish setup or evidence already exists")
    result = {"nonce": nonce, "outcome": "not-committed", "offlineDraft": None, "offlinePublished": None,
              "scratch": str(folder), "packageSha256": package}
    with exclusive(), package_hashes(dense), (r2_guard(prior_nonce, dense) if revision == 3 else retained_guard()):
        baseline = inventory()
        result["protectedPIDsBefore"] = named_protected()
        require(not any(Path(item).is_relative_to(Path(os.path.normcase(ROOT))) for item in baseline) and
                not list(folder.glob("*.lck")) and not list(folder.glob("*.vmss")), "QA VM not safely offline")
        try:
            guard_budget(folder, auxiliary)
            if recheck_shutdown:
                raw_log = (folder / "vmware.log").read_bytes()
                pid = report["loopback"]["vmxPID"]
                require(len(raw_log) <= 2 << 20 and guest_poweroff(raw_log.decode("utf-8", "replace"), pid),
                        "No clean guest-initiated shutdown before automation teardown for the exact VMX PID")
                save_json(report_path(nonce, dense, "-shutdown-recheck"), {"nonce": nonce, "vmxPID": pid,
                          "guestPowerOffBeforeAutomationTeardown": True, "vmxLogSHA256": hashlib.sha256(raw_log).hexdigest(),
                          "bootReportSHA256": hashlib.sha256(report_path(nonce, dense).read_bytes()).hexdigest(),
                          "protectedPIDs": result["protectedPIDsBefore"]})
            verification = {"dense": dense, "prior_nonce": prior_nonce, "prior_release": prior_release}
            if dense and not auxiliary:
                require_publish_space(folder, disk.stat().st_size)
            result["offlineDraft"] = verify_content(disk, nonce, revision - 1, prepared_nonce, revision, **verification)
            checkpoint = (hold_draft_checkpoint(folder, nonce, revision, result["offlineDraft"], auxiliary) if auxiliary
                          else contextlib.nullcontext())
            with checkpoint as receipt:
                if receipt:
                    result["prepublishCheckpoint"] = receipt
                if prepared_nonce:
                    print("Read-only draft and already-staged publish task verified; booting once", flush=True)
                else:
                    print("Read-only Windows marker and clean NTFS/VHDX verified; staging formal publish", flush=True)
                    setup_nonce = secrets.token_hex(12)
                    result["publishSetupNonce"] = setup_nonce
                    stage(vmx, nonce, "publish", publish_task(nonce, revision, prior_release), setup_nonce=setup_nonce, auxiliary=auxiliary)
                vmx.write_text(config(nonce).replace('"serial.log"', f'"{serial}"'), encoding="ascii")
                text = rc.await_marker(vmx, serial, f"LANDIST_PUBLISH_EXIT:{nonce}:", PUBLISH_LIMIT, graceful=True,
                                       child_cap=DISK_CAP, free_floor=FREE_FLOOR, budget_check=lambda: guard_budget(folder, auxiliary))
                require(f"LANDIST_PUBLISH_EXIT:{nonce}:0" in text, "Production publish did not return a successful receipt")
                require('reboot: Power down' in tail(folder / serial, SERIAL_CAP), "No guest CloudOS power-down evidence")
                require(not list(folder.glob("*.lck")), "Published copy still has a lock")
                offline = verify_content(disk, nonce, revision, revision=revision, **verification)
                if dense:
                    committed = commit_record(tail(folder / serial, SERIAL_CAP).splitlines(), nonce, revision)
                    require(committed["publishedReleaseId"] == offline["releaseId"], "Guest commit and offline release disagree")
                    result["retainedFiles"] = {"childSHA256": disk_sha256(disk, time.monotonic() + 90),
                                               "nvramSHA256": disk_sha256(folder / "boot.nvram", time.monotonic() + 5),
                                               "childBytes": disk.stat().st_size}
                    result["freeBytesAfter"] = shutil.disk_usage(folder).free
            result["offlinePublished"] = offline
            result["outcome"] = f"r{revision}-published"
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            result["error"] = str(error)
        finally:
            result["protectedPIDsAfter"] = named_protected()
            result["protectedVMsPreserved"] = result["protectedPIDsAfter"] == result["protectedPIDsBefore"]
            result["publishTail"] = tail(folder / serial, SERIAL_CAP)[-16000:]
            result["retainedR1Unchanged"] = disk_sha256(SOURCE / "rc1-child.vmdk", time.monotonic() + 20) == RETAINED_HASH
            suffix = "-continued" if prepared_nonce else ""
            save_json(report_path(nonce, dense, f"-publish{suffix}"), result)
    print(json.dumps(result), flush=True)
    return result["outcome"] == f"r{revision}-published" and result["protectedVMsPreserved"] and result["retainedR1Unchanged"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=("boot", "boot-r3", "shot", "key", "publish", "publish-r3", "publish-prepared"))
    parser.add_argument("nonce")
    parser.add_argument("action", nargs="?")
    candidate = parser.add_mutually_exclusive_group()
    candidate.add_argument("--dense", dest="dense", action="store_const", const=True, default=False, help="Use the dense-03 package")
    candidate.add_argument("--settle", dest="dense", action="store_const", const="settle", help="Use the settle-04 package and retain a draft checkpoint")
    parser.add_argument("--prior-r2", help="Nonce of the verified corrected r2 parent for dense boot-r3")
    parser.add_argument("--recheck-shutdown", action="store_true", help="Recheck a dense shutdown false negative against the exact VMX log")
    args = parser.parse_args()
    try:
        _, vmx = paths(args.nonce, args.dense)
        require(bool(args.prior_r2) == (args.dense and args.operation == "boot-r3"), "A corrected r2 nonce is required only for dense boot-r3")
        require(not args.recheck_shutdown or (args.dense and args.operation == "publish"), "Shutdown recheck is only for dense r2 publish")
        if args.operation == "boot":
            return 0 if boot(args.nonce, dense=args.dense) else 1
        if args.operation == "boot-r3":
            return 0 if boot(args.nonce, revision=3, dense=args.dense, prior_nonce=args.prior_r2 or R2_NONCE) else 1
        if args.operation == "publish":
            return 0 if publish(args.nonce, dense=args.dense, recheck_shutdown=args.recheck_shutdown) else 1
        if args.operation == "publish-r3":
            return 0 if publish(args.nonce, revision=3, dense=args.dense) else 1
        if args.operation == "publish-prepared":
            require(args.action and not args.dense, "A historical prepared staging nonce is required")
            return 0 if publish(args.nonce, args.action) else 1
        if args.operation == "shot":
            print(shot(vmx, args.action))
        else:
            keyboard(vmx, args.action)
        return 0
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    raise SystemExit(main())
